// Tests that a git a caller runs with StopOnCancel removes its lock files when its context ends,
// rather than being killed with them left behind.
package git_test

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("StopOnCancel", func() {
	It("asks a git whose context ends to stop, so it removes its lock files", func(ctx SpecContext) {
		work := fixtureTempDir()
		gitFixture(work, "init", "-q", "-b", "main")
		writeFixtureFile(work, "a.txt", "a\n")
		gitFixture(work, "add", "-A")
		gitFixture(work, "commit", "-q", "-m", "a")
		sha := gitFixture(work, "rev-parse", "HEAD")

		running, cancel := context.WithCancel(ctx)
		defer cancel()
		cmd := exec.CommandContext(running, "git", "update-ref", "--stdin")
		cmd.Dir = work
		git.StopOnCancel(cmd)
		stdin, err := cmd.StdinPipe()
		Expect(err).NotTo(HaveOccurred())
		stdout, err := cmd.StdoutPipe()
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd.Start()).To(Succeed())

		// A prepared transaction holds its refs' locks until it commits or git exits.
		_, err = io.WriteString(stdin, "start\ncreate refs/heads/held "+sha+"\nprepare\n")
		Expect(err).NotTo(HaveOccurred())
		replies := bufio.NewScanner(stdout)
		for _, want := range []string{"start: ok", "prepare: ok"} {
			Expect(replies.Scan()).To(BeTrue(), "git update-ref answers %q", want)
			Expect(replies.Text()).To(Equal(want))
		}
		lock := filepath.Join(work, ".git", "refs", "heads", "held.lock")
		Expect(lock).To(BeAnExistingFile())

		cancel()
		Expect(cmd.Wait()).To(HaveOccurred(), "the git is stopped")
		Expect(lock).NotTo(BeAnExistingFile(), "a git stopped because its context ended removes its locks")
	})
})
