//go:build !wasm && (onepassword_bundled || onepassword_sideload)

package context

import (
	gocontext "context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sync/errgroup"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(request *http.Request) (*http.Response, error) { return r(request) }

// serviceAccountToken is shaped as 1Password's are, for an account at address
// that does not exist.
func serviceAccountToken(address string) string {
	encoded, err := json.Marshal(map[string]any{
		"signInAddress": address, "email": "commonsdb@1passwordserviceaccounts.com", "srpX": strings.Repeat("a", 64),
		"userAuth":  map[string]any{"method": "SRPg-4096", "alg": "PBES2g-HS256", "iterations": 650000, "salt": strings.Repeat("A", 22)},
		"muk":       map[string]any{"alg": "A256GCM", "ext": true, "k": strings.Repeat("A", 43), "key_ops": []string{"encrypt", "decrypt"}, "kty": "oct", "kid": "mp"},
		"secretKey": "A3-ABCDEF-ABCDEF-ABCDE-ABCDE-ABCDE-ABCDE", "deviceUuid": strings.Repeat("a", 26),
		"throttleSecret": map[string]any{"seed": strings.Repeat("a", 64), "uuid": strings.Repeat("A", 26)},
	})
	Expect(err).NotTo(HaveOccurred())
	return "ops_" + base64.RawURLEncoding.EncodeToString(encoded)
}

var _ = ginkgo.Describe("1Password's own core", ginkgo.Serial, func() {
	const reference = "op://prod/postgres/password"
	var asked []string
	var answer roundTrip

	ginkgo.BeforeEach(func() {
		useOnePasswordCore()
		envCache.Flush()
		asked = nil
		answer = func(*http.Request) (*http.Response, error) { return nil, errors.New("nobody home") }
		previous := http.DefaultClient
		http.DefaultClient = &http.Client{Transport: roundTrip(func(request *http.Request) (*http.Response, error) {
			asked = append(asked, request.Method+" "+request.URL.String())
			return answer(request)
		})}
		ginkgo.DeferCleanup(func() { http.DefaultClient = previous })
	})

	lookup := func(token string) error {
		ginkgo.GinkgoT().Setenv("OP_SERVICE_ACCOUNT_TOKEN", token)
		_, err := GetEnvStringFromCache(New(), reference, "")
		return err
	}

	ginkgo.It("signs in at the account's own address, and keeps the token out of errors", func() {
		token := serviceAccountToken("acme.1password.com")
		err := lookup(token)
		Expect(err).To(MatchError(And(ContainSubstring("sign in to 1password"), ContainSubstring("nobody home"),
			Not(ContainSubstring("wasm stack")), Not(ContainSubstring(token)))))
		Expect(asked).To(Equal([]string{"POST https://acme.1password.com/api/v3/auth/start"}))
	})

	ginkgo.It("refuses a token that is not one", func() {
		Expect(lookup("ops_nonsense")).To(MatchError(And(ContainSubstring("invalid service account token"), Not(ContainSubstring("ops_nonsense")))))
		Expect(asked).To(BeEmpty())
	})

	ginkgo.It("still works after a lookup that was given up", func() {
		token := serviceAccountToken("acme.1password.com")
		read := func(ctx Context) error { _, err := onePassword.read(ctx, token, reference); return err }
		Expect(read(New())).To(HaveOccurred(), "loads the core")
		ctx, cancel := New().WithTimeout(50 * time.Millisecond)
		defer cancel()
		answer = func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		}
		Expect(read(ctx)).To(MatchError(gocontext.DeadlineExceeded))
		answer = func(*http.Request) (*http.Response, error) { return nil, errors.New("nobody home") }
		Expect(read(New())).To(MatchError(ContainSubstring("nobody home")))
	})

	ginkgo.It("serves several accounts at once", func() {
		var group errgroup.Group
		var mu sync.Mutex
		http.DefaultClient = &http.Client{Transport: roundTrip(func(request *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, request.URL.Host)
			return nil, errors.New("nobody home")
		})}
		for _, account := range []string{"a", "b", "c", "a"} {
			token := serviceAccountToken(account + ".1password.com")
			group.Go(func() error {
				if _, err := onePassword.read(New(), token, reference); err == nil || !strings.Contains(err.Error(), "nobody home") {
					return fmt.Errorf("account %s: %w", account, err)
				}
				return nil
			})
		}
		Expect(group.Wait()).To(Succeed())
		Expect(asked).To(ConsistOf("a.1password.com", "b.1password.com", "c.1password.com", "a.1password.com"))
	})

	ginkgo.It("reads through the signed-in op without a token", func() {
		dir := ginkgo.GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "op"), []byte("#!/bin/sh\nprintf from-op\n"), 0o700)).To(Succeed()) //nolint:gosec
		ginkgo.GinkgoT().Setenv("PATH", dir)
		ginkgo.GinkgoT().Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
		Expect(GetEnvStringFromCache(New(), reference, "")).To(Equal("from-op"))
		Expect(asked).To(BeEmpty())
	})
})

type fakeOnePasswordSession struct {
	onePasswordSession
	read   func(reference string) (string, error)
	record onePasswordCoreItem
}

func (s fakeOnePasswordSession) resolve(_ gocontext.Context, reference string) (string, error) {
	return s.read(reference)
}

func (s fakeOnePasswordSession) item(gocontext.Context, string, string) (onePasswordCoreItem, error) {
	return s.record, nil
}

var _ = ginkgo.Describe("1Password core sessions", func() {
	var signedIn []string
	var read func(token, reference string) (string, error)
	signIn := func(_ gocontext.Context, token string) (onePasswordSession, error) {
		signedIn = append(signedIn, token)
		return fakeOnePasswordSession{read: func(reference string) (string, error) { return read(token, reference) }}, nil
	}
	ginkgo.BeforeEach(func() {
		signedIn = nil
		read = func(token, reference string) (string, error) { return token + " read " + reference, nil }
	})
	loaded := func() (onePasswordSignIn, error) { return signIn, nil }

	ginkgo.It("signs each account in once and gives the core one call at a time", func() {
		busy := make(chan struct{}, 1)
		read = func(token, reference string) (string, error) {
			select {
			case busy <- struct{}{}:
			default:
				return "", errors.New("two calls at once")
			}
			time.Sleep(time.Millisecond)
			<-busy
			return token + reference, nil
		}
		core := newOnePasswordCore(loaded, true)
		var group errgroup.Group
		for i := range 20 {
			token := []string{"a", "b"}[i%2]
			group.Go(func() error {
				value, err := core.read(New(), token, "x")
				if err == nil && value != token+"x" {
					err = fmt.Errorf("%s got %s", token, value)
				}
				return err
			})
		}
		Expect(group.Wait()).To(Succeed())
		Expect(signedIn).To(ConsistOf("a", "b"))
	})

	ginkgo.DescribeTable("a lookup that hangs", func(shared bool, other string) {
		hanging, release := make(chan struct{}), make(chan struct{})
		read = func(token, _ string) (string, error) {
			if token == "slow" {
				close(hanging)
				<-release
			}
			return "read", nil
		}
		core := newOnePasswordCore(loaded, shared)
		var group errgroup.Group
		group.Go(func() error { _, err := core.read(New(), "slow", "x"); return err })
		<-hanging
		for token, outcome := range map[string]string{"slow": "waits", "quick": other} {
			ctx, cancel := New().WithTimeout(50 * time.Millisecond)
			_, err := core.read(ctx, token, "x")
			cancel()
			if outcome == "waits" {
				Expect(err).To(And(MatchError(ContainSubstring("another 1password lookup")), MatchError(gocontext.DeadlineExceeded)), token)
			} else {
				Expect(err).NotTo(HaveOccurred(), token)
			}
		}
		close(release)
		Expect(group.Wait()).To(Succeed())
	},
		ginkgo.Entry("holds up its own account when each has a core", false, "goes on"),
		ginkgo.Entry("holds up every account when they share one", true, "waits"),
	)

	ginkgo.It("keeps a limited number of accounts signed in", func() {
		core := newOnePasswordCore(loaded, false)
		for i := range maxOnePasswordSessions + 1 {
			Expect(core.read(New(), fmt.Sprint(i), "x")).To(Equal(fmt.Sprint(i) + " read x"))
		}
		Expect(core.accounts).To(HaveLen(1))
	})

	ginkgo.It("signs in again, once, when a session has ended", func() {
		core := newOnePasswordCore(loaded, true)
		Expect(core.read(New(), "a", "x")).To(Equal("a read x"))
		reads := 0
		read = func(string, string) (string, error) {
			if reads++; reads == 1 {
				return "", fmt.Errorf("expired: %w", errOnePasswordSession)
			}
			return "renewed", nil
		}
		Expect(core.read(New(), "a", "x")).To(Equal("renewed"))
		Expect(signedIn).To(Equal([]string{"a", "a"}))
		read = func(string, string) (string, error) { return "", errOnePasswordSession }
		_, err := core.read(New(), "a", "x")
		Expect(err).To(HaveOccurred())
		Expect(signedIn).To(HaveLen(3))
	})

	ginkgo.It("keeps the session after an error of the reference's own", func() {
		core := newOnePasswordCore(loaded, true)
		read = func(string, string) (string, error) {
			return "", errors.New("no item matched the reference, token a-token")
		}
		_, err := core.read(New(), "a-token", "x")
		Expect(err).To(MatchError("read 1password: no item matched the reference, token REDACTED"))
		_, _ = core.read(New(), "a-token", "x")
		Expect(signedIn).To(HaveLen(1))
	})

	ginkgo.It("goes on loading after its first caller gives up, and allows time for it until then", func() {
		proceed := make(chan struct{})
		core := newOnePasswordCore(func() (onePasswordSignIn, error) { <-proceed; return signIn, nil }, true)
		ctx, cancel := New().WithTimeout(time.Millisecond)
		defer cancel()
		_, err := core.read(ctx, "a", "x")
		Expect(err).To(And(MatchError(ContainSubstring("core to load")), MatchError(gocontext.DeadlineExceeded)))
		Expect(core.warmUp()).To(Equal(onePasswordLoadTime))
		close(proceed)
		Expect(core.read(New(), "a", "x")).To(Equal("a read x"))
		Expect(core.warmUp()).To(BeZero())
	})

	ginkgo.It("tries a failed load again", func() {
		attempts := 0
		core := newOnePasswordCore(func() (onePasswordSignIn, error) {
			if attempts++; attempts == 1 {
				return nil, errors.New("no such file")
			}
			return signIn, nil
		}, true)
		_, err := core.read(New(), "a", "x")
		Expect(err).To(MatchError("no such file"))
		Expect(core.read(New(), "a", "x")).To(Equal("a read x"))
	})

	ginkgo.It("refers to fields by ID and leaves their values behind", func() {
		var record onePasswordCoreItem
		Expect(json.Unmarshal([]byte(`{"title":"Database","sections":[{"id":"add more","title":"Extra"}],"fields":[
			{"id":"password","title":"password","value":"must-not-escape"},
			{"id":"abc","title":"PIN: 2","sectionId":"add more","value":"must-not-escape"},
			{"id":"blank","title":"","value":"must-not-escape"}]}`), &record)).To(Succeed())
		core := newOnePasswordCore(func() (onePasswordSignIn, error) {
			return func(gocontext.Context, string) (onePasswordSession, error) {
				return fakeOnePasswordSession{record: record}, nil
			}, nil
		}, true)
		fields, err := core.fields(New(), "a", "v", "i")
		Expect(err).NotTo(HaveOccurred())
		Expect(fields).To(Equal([]OnePasswordField{
			{ID: "password", Label: "password", Reference: "op://v/i/password"},
			{ID: "abc", Label: "PIN: 2", Section: "Extra", Reference: "op://v/i/add more/abc"},
		}))
		Expect(fmt.Sprint(record)).NotTo(ContainSubstring("must-not-escape"))
		for _, field := range fields {
			Expect(validateOnePasswordReference(field.Reference)).To(Equal(field.Reference))
		}
	})
})
