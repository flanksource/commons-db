package githubevents_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons-db/webhookauth"
)

var _ = Describe("the webhook handler", func() {
	const secret = "fixture-secret"
	var (
		stored  *log
		handler http.Handler
	)
	BeforeEach(func() {
		stored = newLog()
		verifier, err := webhookauth.New(webhookauth.Auth{Github: &webhookauth.Github{Token: types.EnvVar{ValueStatic: secret}}},
			webhookauth.Options{Resolve: func(v types.EnvVar) (string, error) { return v.ValueStatic, nil }})
		Expect(err).NotTo(HaveOccurred())
		handler, err = githubevents.NewHandler(githubevents.HandlerOptions{Verifier: verifier, Log: stored, Now: func() time.Time { return start }})
		Expect(err).NotTo(HaveOccurred())
	})
	deliver := func(name, body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		request := httptest.NewRequest(http.MethodPost, "/github", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-GitHub-Event", name)
		request.Header.Set("X-GitHub-Delivery", "d-1")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		for _, apply := range edit {
			apply(request)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	body := func() string {
		return encoded(object{"action": "opened", "pull_request": pull(1), "repository": repository(1), "installation": object{"id": 42}, "sender": object{"login": "sam"}})
	}

	It("stores an event before it answers, without the signature", func() {
		sent := body()
		Expect(deliver("pull_request", sent).Code).To(Equal(http.StatusAccepted))
		Expect(stored.of(account)).To(HaveExactElements(githubevents.Event{ID: "d-1", Name: "pull_request", Action: "opened", ReceivedAt: start, Host: "github.com",
			OwnerID: 7, Owner: "acme", InstallationID: 42, RepositoryID: 1, Repository: "acme/rules", Sender: "sam", Payload: []byte(sent)}))
		Expect(encoded(stored.of(account))).NotTo(ContainSubstring("sha256="))
	})

	It("answers 503 when the event could not be stored", func() {
		stored.err = errors.New("no space on /var/private")
		response := deliver("pull_request", body())
		Expect(response.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(response.Header().Get("Retry-After")).NotTo(BeEmpty())
		Expect(response.Body.String()).NotTo(ContainSubstring("private"))
	})

	It("accepts a ping, which belongs to no account, without storing it", func() {
		Expect(deliver("ping", `{"zen":"Keep it logically awesome."}`).Code).To(Equal(http.StatusAccepted))
		Expect(stored.events).To(BeEmpty())
	})

	DescribeTable("refuses", func(status int, name, body string, edit func(*http.Request)) {
		Expect(deliver(name, body, edit).Code).To(Equal(status))
		Expect(stored.events).To(BeEmpty())
	},
		Entry("a wrong signature", http.StatusUnauthorized, "push", "{}", func(r *http.Request) { r.Header.Set("X-Hub-Signature-256", "sha256=00") }),
		Entry("another method", http.StatusMethodNotAllowed, "push", "{}", func(r *http.Request) { r.Method = http.MethodGet }),
		Entry("a form", http.StatusUnsupportedMediaType, "push", "{}", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }),
		Entry("no delivery id", http.StatusBadRequest, "push", "{}", func(r *http.Request) { r.Header.Del("X-GitHub-Delivery") }),
		Entry("an event posing as an API read", http.StatusBadRequest, githubevents.ReconcileEvent, "{}", func(*http.Request) {}),
		Entry("a body that is not JSON", http.StatusBadRequest, "push", "{", func(*http.Request) {}),
	)
})
