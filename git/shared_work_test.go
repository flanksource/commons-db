package git_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a fetch its caller stops waiting for", func() {
	DescribeTable("is run again by the retry only when it was stopped", func(ctx SpecContext, background bool, restarts int) {
		fixture := newBareRepo("slow")
		remote := newHTTPRemote(fixture.Root, false)
		clean := newRepository(remote.URL(fixture), git.Auth{Username: remote.User, Password: remote.Password})
		_, err := (&git.Cache{Root: GinkgoT().TempDir()}).History(ctx, clean, fixture.Main, git.HistoryOptions{})
		Expect(err).NotTo(HaveOccurred())
		one := remote.uploadPacks()
		var requests atomic.Int64
		started, release := make(chan struct{}, 8), make(chan struct{})
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, authorized := r.BasicAuth(); authorized && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
				requests.Add(1)
				started <- struct{}{}
				<-release
			}
			remote.Server.Config.Handler.ServeHTTP(w, r)
		}))
		DeferCleanup(slow.Close)
		unblock := sync.OnceFunc(func() { close(release) })
		DeferCleanup(unblock)
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		repo := newRepository(slow.URL+"/"+filepath.Base(fixture.Path), git.Auth{Username: remote.User, Password: remote.Password})
		history := func(ctx context.Context) ([]git.Commit, error) {
			return cache.History(ctx, repo, fixture.Main, git.HistoryOptions{})
		}
		reading := context.Context(ctx)
		if background {
			reading = git.WithBackgroundFetch(ctx)
		}
		request, leave := context.WithCancel(reading)
		abandoned := make(chan error, 1)
		go func() {
			_, err := history(request)
			abandoned <- err
		}()
		Eventually(started).WithContext(ctx).Should(Receive())
		leave()
		Eventually(abandoned).WithContext(ctx).Should(Receive(HaveOccurred()))
		unblock()

		commits, err := history(reading)

		Expect(err).NotTo(HaveOccurred())
		Expect(commits).To(HaveLen(2))
		Expect(requests.Load()).To(BeEquivalentTo(one + restarts))
	},
		Entry("by default it stops with the caller", SpecTimeout(30*time.Second), false, 1),
		Entry("WithBackgroundFetch it finishes", SpecTimeout(30*time.Second), true, 0),
	)
})
