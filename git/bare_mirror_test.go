// Tests that a Bare mirror of a remote is cloned whole or not at all, fetched from the remote's current
// URL with credentials that never reach argv or config, and maintained as it is fetched.
package git_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare mirror", func() {
	var fixture bareRepo
	var remote *httpRemote
	var repo *git.Repository
	var dir string
	BeforeEach(func() {
		fixture = newBareRepo("mirrored")
		remote = newHTTPRemote(fixture.Root, false)
		repo = newRepository(remote.URL(fixture), git.Auth{Username: remote.User, Password: remote.Password})
		dir = filepath.Join(fixtureTempDir(), "mirrors", "mirrored.git")
		Expect(os.MkdirAll(filepath.Dir(dir), 0o755)).To(Succeed())
	})

	It("clones every ref of the remote, without its credentials in argv or config", func(ctx SpecContext) {
		argvLog := argvRecorder()
		mirror, err := git.CloneMirror(ctx, dir, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(mirror.Dir).To(Equal(dir))
		Expect(mirror.Resolve(ctx, "refs/heads/feature")).To(Equal(fixture.Feature))
		Expect(mirror.Resolve(ctx, "refs/tags/v1-lite")).To(Equal(fixture.First))

		argv, err := os.ReadFile(argvLog)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(argv)).To(ContainSubstring("clone"))
		config, err := os.ReadFile(filepath.Join(dir, "config"))
		Expect(err).NotTo(HaveOccurred())
		for _, leaked := range []string{string(argv), string(config)} {
			Expect(leaked).NotTo(ContainSubstring(remote.Password))
		}
	})

	It("leaves nothing behind when the clone is cut off", func(ctx SpecContext) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := git.CloneMirror(cancelled, dir, repo)
		Expect(err).To(HaveOccurred())
		entries, err := os.ReadDir(filepath.Dir(dir))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty(), "neither the mirror nor a partial clone beside it")
	})

	It("fetches the remote's new refs and prunes the ones it deleted", func(ctx SpecContext) {
		mirror, err := git.CloneMirror(ctx, dir, repo)
		Expect(err).NotTo(HaveOccurred())
		gitFixture(fixture.Path, "branch", "added", fixture.First)
		gitFixture(fixture.Path, "branch", "-D", "feature")

		Expect(mirror.FetchMirror(ctx, repo)).To(Succeed())
		Expect(mirror.Resolve(ctx, "refs/heads/added")).To(Equal(fixture.First))
		_, err = mirror.Resolve(ctx, "refs/heads/feature")
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
	})

	It("fetches from the remote's current URL, once it moved, without its credentials in config", func(ctx SpecContext) {
		mirror, err := git.CloneMirror(ctx, dir, repo)
		Expect(err).NotTo(HaveOccurred())
		renamed := fixture
		renamed.Path = filepath.Join(fixture.Root, "renamed.git")
		Expect(os.Rename(fixture.Path, renamed.Path)).To(Succeed())
		gitFixture(renamed.Path, "branch", "added", fixture.First)
		moved := newRepository(remote.URL(renamed), git.Auth{Username: remote.User, Password: remote.Password})

		Expect(mirror.FetchMirror(ctx, moved)).To(Succeed())
		Expect(mirror.Resolve(ctx, "refs/heads/added")).To(Equal(fixture.First))
		Expect(gitFixture(dir, "remote", "get-url", "origin")).To(Equal(moved.URL.Clone))
		config, err := os.ReadFile(filepath.Join(dir, "config"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(config)).NotTo(ContainSubstring(remote.Password))
	})

	It("maintains itself before a fetch that leaves it due returns", func(ctx SpecContext) {
		mirror, err := git.CloneMirror(ctx, dir, repo)
		Expect(err).NotTo(HaveOccurred())
		// The fetch keeps its own pack, about as large as the clone's: two packs are due for
		// maintenance, both by gc's pack limit and by geometric repacking's progression.
		gitFixture(dir, "config", "fetch.unpackLimit", "1")
		gitFixture(dir, "config", "gc.autoPackLimit", "1")
		work := filepath.Join(fixture.Root, "work")
		for index := range 12 {
			writeFixtureFile(work, fmt.Sprintf("more/%d.txt", index), fmt.Sprintf("more %d\n", index))
		}
		gitFixture(work, "add", "-A")
		gitFixture(work, "commit", "-q", "-m", "more")
		gitFixture(work, "push", "-q", fixture.Path, "HEAD:refs/heads/more")

		Expect(mirror.FetchMirror(ctx, repo)).To(Succeed())
		packs := regexp.MustCompile(`(?m)^packs: (\d+)$`).FindStringSubmatch(gitFixture(dir, "count-objects", "-v"))[1]
		Expect(packs).To(Equal("1"), "the fetch's pack and the clone's were packed together before FetchMirror returned")
	})
})
