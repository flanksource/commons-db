package search_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/search"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSearch(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Search Suite")
}

// fakeProvider answers pull requests from a fixed list; every other Provider method is left unimplemented.
type fakeProvider struct {
	git.Provider
	pulls       []git.PullRequest
	unsupported bool
	listErr     error
}

func (f fakeProvider) SupportsPullRequests() bool { return !f.unsupported }

func (f fakeProvider) GetPullRequest(_ context.Context, _ git.RepoURL, number int) (git.PullRequest, error) {
	for _, pr := range f.pulls {
		if pr.Number == number {
			return pr, nil
		}
	}
	return git.PullRequest{}, fmt.Errorf("pull request %d not found", number)
}

func (f fakeProvider) ListPullRequests(context.Context, git.RepoURL, git.ListPullRequestsOptions) ([]git.PullRequest, error) {
	return f.pulls, f.listErr
}

type commitHits struct {
	name string
	hits []search.Hit
}

func (s commitHits) Name() string      { return s.name }
func (s commitHits) Kind() search.Kind { return search.KindCommit }
func (s commitHits) Search(context.Context, search.Query) ([]search.Hit, error) {
	return slices.Clone(s.hits), nil
}

// commitFixture is a bare repository whose main branch holds the commits made with these subjects, oldest first;
// SHAs maps each subject to its commit.
type commitFixture struct {
	URL  string
	SHAs map[string]string
}

func newCommitFixture(subjects ...string) commitFixture {
	GinkgoHelper()
	root, err := filepath.EvalSymlinks(GinkgoT().TempDir())
	Expect(err).NotTo(HaveOccurred())
	work := filepath.Join(root, "work")
	Expect(os.MkdirAll(work, 0o755)).To(Succeed())
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.org",
			"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.org")
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "git %s: %s", strings.Join(args, " "), out)
		return strings.TrimSpace(string(out))
	}
	run(work, "init", "-q", "-b", "main")
	fixture := commitFixture{SHAs: map[string]string{}}
	for i, subject := range subjects {
		Expect(os.WriteFile(filepath.Join(work, "file.txt"), []byte(fmt.Sprint(i)), 0o644)).To(Succeed())
		run(work, "add", "-A")
		run(work, "commit", "-q", "-m", subject)
		fixture.SHAs[subject] = run(work, "rev-parse", "HEAD")
	}
	bare := filepath.Join(root, "rules.git")
	run(root, "clone", "-q", "--bare", work, bare)
	fixture.URL = "file://" + bare
	return fixture
}
