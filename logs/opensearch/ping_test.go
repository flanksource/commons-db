package opensearch

import (
	gocontext "context"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
)

var _ = Describe("Connecting to a cluster", func() {
	It("stops waiting for a stalled search when the caller's context ends", func() {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		DeferCleanup(server.Close)
		DeferCleanup(func() { close(release) })
		deadline, cancel := gocontext.WithTimeout(gocontext.Background(), 50*time.Millisecond)
		DeferCleanup(cancel)

		failed := make(chan error, 1)
		go func() {
			ctx := context.NewContext(deadline)
			searcher, err := New(ctx, Backend{Address: server.URL}, nil)
			if err == nil {
				_, err = searcher.SearchRaw(ctx, Request{Index: "logs", Query: `{}`, Limit: "1"})
			}
			failed <- err
		}()
		Eventually(failed, 5*time.Second).Should(Receive(MatchError(gocontext.DeadlineExceeded)))
	})
})
