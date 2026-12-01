// Tests that a git run in the isolated environment starts none of git's automatic maintenance
// after it writes: a repository is maintained only when a caller asks, under its lock.
package command

import (
	"context"
	"os"
	"path/filepath"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a git that writes", func() {
	It("starts no automatic maintenance", func() {
		dir := GinkgoT().TempDir()
		env := Environment(Config{"user.name", "Fixture"}, Config{"user.email", "fixture@example.test"})
		run := func(args ...string) string {
			GinkgoHelper()
			result, err := Run(context.Background(), Options{Directory: dir, Environment: env, Args: args})
			Expect(err).NotTo(HaveOccurred(), "git %v: %s", args, result.Stderr)
			return string(result.Output)
		}
		commit := func(content string) {
			GinkgoHelper()
			Expect(os.WriteFile(filepath.Join(dir, "a.txt"), []byte(content), 0o644)).To(Succeed())
			run("add", "a.txt")
			run("commit", "--quiet", "--message="+content)
		}
		packs := func() string {
			GinkgoHelper()
			return regexp.MustCompile(`(?m)^packs: (\d+)$`).FindStringSubmatch(run("count-objects", "-v"))[1]
		}
		run("init", "--quiet")
		// More than one pack is due for automatic maintenance, which then runs before the
		// writing git exits rather than in the background, so the spec sees it.
		for _, setting := range [][2]string{{"gc.autoPackLimit", "1"}, {"gc.autoDetach", "false"}, {"maintenance.autoDetach", "false"}} {
			run("config", setting[0], setting[1])
		}
		commit("a\n")
		run("repack", "-d", "-q")
		commit("b\n")
		run("repack", "-d", "-q")
		Expect(packs()).To(Equal("2"))

		commit("c\n")
		Expect(packs()).To(Equal("2"), "automatic maintenance would have packed the repository into one pack")
	})
})
