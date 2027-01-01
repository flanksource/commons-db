package webhookauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	"github.com/go-jose/go-jose/v4"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("published keys", func() {
	var (
		published jose.JSONWebKey
		fetches   atomic.Int32
		answer    http.HandlerFunc
		keys      *keySet
	)
	serve := func(w http.ResponseWriter, entries ...any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": entries})
	}
	BeforeEach(func() {
		private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		Expect(err).NotTo(HaveOccurred())
		published = jose.JSONWebKey{Key: private.Public(), KeyID: "one", Algorithm: "ES256", Use: "sig"}
		fetches.Store(0)
		answer = func(w http.ResponseWriter, _ *http.Request) { serve(w, published) }
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fetches.Add(1)
			answer(w, r)
		}))
		DeferCleanup(server.Close)
		keys = &keySet{url: server.URL}
	})

	It("are used while others are being fetched", func(ctx SpecContext) {
		Expect(keys.key(ctx, "one", "ES256")).To(Equal(published.Key))
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })
		answer = func(http.ResponseWriter, *http.Request) { <-release }
		keys.mu.Lock()
		keys.attempted = time.Now().Add(-refetchAfter)
		keys.mu.Unlock()
		go func() { _, _ = keys.key(ctx, "two", "ES256") }()
		Eventually(fetches.Load).Should(BeEquivalentTo(2))
		Expect(keys.key(ctx, "one", "ES256")).To(Equal(published.Key))
	}, SpecTimeout(5*time.Second))

	It("are fetched once for all who wait, even when the first gives up", func(ctx SpecContext) {
		blocked, release := context.WithCancel(ctx)
		defer release()
		answer = func(w http.ResponseWriter, _ *http.Request) {
			<-blocked.Done()
			serve(w, published)
		}
		impatient, cancel := context.WithCancel(ctx)
		first, second := make(chan error, 1), make(chan error, 1)
		ask := func(ctx context.Context, result chan error) {
			_, err := keys.key(ctx, "one", "ES256")
			result <- err
		}
		go ask(impatient, first)
		Eventually(fetches.Load).Should(BeEquivalentTo(1))
		go ask(ctx, second)
		cancel()
		Eventually(first).Should(Receive(MatchError(context.Canceled)))
		release()
		Eventually(second).Should(Receive(BeNil()))
		Expect(fetches.Load()).To(BeEquivalentTo(1))
	}, SpecTimeout(5*time.Second))

	It("are not fetched again right after a failure", func(ctx SpecContext) {
		answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
		for range 3 {
			_, err := keys.key(ctx, "one", "ES256")
			Expect(err).To(MatchError(ContainSubstring("502")))
		}
		Expect(fetches.Load()).To(BeEquivalentTo(1))

		answer = func(w http.ResponseWriter, _ *http.Request) { serve(w, published) }
		keys.mu.Lock()
		keys.attempted = time.Now().Add(-retryAfter)
		keys.mu.Unlock()
		Expect(keys.key(ctx, "one", "ES256")).To(Equal(published.Key))
	})

	It("are usable beside one of an unsupported type", func(ctx SpecContext) {
		answer = func(w http.ResponseWriter, _ *http.Request) {
			serve(w, map[string]any{"kty": "FUTURE", "kid": "new"}, published)
		}
		Expect(keys.key(ctx, "one", "ES256")).To(Equal(published.Key))
	})

	It("must be a key set", func(ctx SpecContext) {
		answer = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"error":"moved"}`)) }
		_, err := keys.key(ctx, "one", "ES256")
		Expect(err).To(MatchError(ContainSubstring("not a JSON web key set")))
	})
})
