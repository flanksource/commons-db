package pullrequests_test

import (
	"testing"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/pullrequests"
	"github.com/flanksource/commons-db/git/pullrequests/pullrequeststest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPullRequests(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Pull Requests Suite")
}

// world is a fixture remote with commits a, b and c, and the pull requests
// 1 (merged, head a), 2 (open, head b, merge c) and 3 (closed, head a).
type world struct {
	*pullrequeststest.Fixture
	commits map[string]string
}

func newWorld(options pullrequests.Options) world {
	GinkgoHelper()
	f := pullrequeststest.New(GinkgoT(), pullrequeststest.Options{Collection: options})
	w := world{Fixture: f, commits: map[string]string{}}
	for _, name := range []string{"a", "b", "c"} {
		w.commits[name] = f.Commit(name)
	}
	w.SetRef("refs/pull/1/head", w.commits["a"])
	w.SetRef("refs/pull/2/head", w.commits["b"])
	w.SetRef("refs/pull/2/merge", w.commits["c"])
	w.SetRef("refs/pull/3/head", w.commits["a"])
	f.Provider.Set(w.pull(1, git.PullRequestMerged, "a"), w.pull(2, git.PullRequestOpen, "b"), w.pull(3, git.PullRequestClosed, "a"))
	DeferCleanup(func() { Expect(f.Errors()).To(BeEmpty()) })
	return w
}

func (w world) pull(number int, state git.PullRequestState, head string) git.PullRequest {
	pr := git.PullRequest{Number: number, State: state, Base: "main", Head: "feature", Title: "change", HeadSHA: w.commits[head],
		HeadRepository: pullrequeststest.DefaultRepository}
	if state != git.PullRequestOpen {
		pr.ClosedAt = time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	}
	return pr
}

func numbers(page pullrequests.Page) []int {
	out := []int{}
	for _, row := range page.Items {
		out = append(out, row.Number)
	}
	return out
}
