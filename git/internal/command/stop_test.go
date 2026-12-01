// Tests that a git Run stops because its context ended removes its lock files before it exits,
// rather than being killed with them left behind.
package command

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a git whose context ends", func() {
	It("removes the lock files it holds", func() {
		dir := GinkgoT().TempDir()
		env := Environment(Config{"user.name", "Fixture"}, Config{"user.email", "fixture@example.test"})
		run := func(args ...string) {
			GinkgoHelper()
			result, err := Run(context.Background(), Options{Directory: dir, Environment: env, Args: args})
			Expect(err).NotTo(HaveOccurred(), "git %v: %s", args, result.Stderr)
		}
		run("init", "--quiet")
		Expect(os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)).To(Succeed())
		run("add", "a.txt")
		run("commit", "--quiet", "--message=a")
		Expect(os.WriteFile(filepath.Join(dir, "a.txt"), []byte("b\n"), 0o644)).To(Succeed())

		// commit --all holds the index's lock while its editor runs, and this editor runs until
		// the spec ends. It writes nothing to git's output, so git's exit alone ends Run.
		editing, release := filepath.Join(dir, "editing"), filepath.Join(dir, "release")
		DeferCleanup(func() { Expect(os.WriteFile(release, nil, 0o644)).To(Succeed()) })
		editor := fmt.Sprintf("exec >/dev/null 2>&1; touch %q; while [ ! -e %q ]; do sleep 0.1; done #", editing, release)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := Run(ctx, Options{Directory: dir, Environment: env, Args: []string{"-c", "core.editor=" + editor, "commit", "--all"}})
			done <- err
		}()
		Eventually(editing, StopGrace).Should(BeAnExistingFile())
		lock := filepath.Join(dir, ".git", "index.lock")
		Expect(lock).To(BeAnExistingFile())

		cancel()
		Eventually(done, StopGrace).Should(Receive(HaveOccurred()))
		Expect(lock).NotTo(BeAnExistingFile(), "a git stopped because its context ended removes its locks")
	})
})
