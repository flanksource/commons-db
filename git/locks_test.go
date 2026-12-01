// Tests that RemoveLocks deletes the lock files a killed git leaves in a repository, and only
// those.
package git_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("RemoveLocks", func() {
	It("removes the lock files a killed git leaves in a repository", func() {
		root := fixtureTempDir()
		bare := filepath.Join(root, "bare.git")
		work := filepath.Join(root, "work")
		gitFixture(root, "init", "-q", "--bare", bare)
		gitFixture(root, "init", "-q", work)
		// Ref, packed-refs, HEAD and index locks, a linked worktree's own, and the commit-graph and
		// multi-pack-index locks of maintenance.
		stale := []string{
			filepath.Join(bare, "packed-refs.lock"),
			filepath.Join(bare, "refs", "heads", "feature", "run.lock"),
			filepath.Join(bare, "HEAD.lock"),
			filepath.Join(bare, "worktrees", "main", "index.lock"),
			filepath.Join(bare, "objects", "info", "commit-graph.lock"),
			filepath.Join(bare, "objects", "pack", "multi-pack-index.lock"),
			filepath.Join(work, ".git", "index.lock"),
		}
		// Never git's: the loose objects' folders hold no locks, so they aren't read, and a file
		// outside the git directory isn't git's.
		kept := []string{
			filepath.Join(bare, "objects", "ab", "cdef.lock"),
			filepath.Join(work, "notes.lock"),
		}
		for _, file := range append(append([]string{}, stale...), kept...) {
			Expect(os.MkdirAll(filepath.Dir(file), 0o755)).To(Succeed())
			Expect(os.WriteFile(file, nil, 0o644)).To(Succeed())
		}

		Expect(git.RemoveLocks(bare)).To(Succeed())
		Expect(git.RemoveLocks(filepath.Join(work, ".git"))).To(Succeed())
		for _, file := range stale {
			Expect(file).NotTo(BeAnExistingFile())
		}
		for _, file := range kept {
			Expect(file).To(BeAnExistingFile())
		}
	})

	It("says which repository it couldn't read", func() {
		missing := filepath.Join(fixtureTempDir(), "missing.git")
		Expect(git.RemoveLocks(missing)).To(MatchError(ContainSubstring("remove the lock files in " + missing)))
	})
})
