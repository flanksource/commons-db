// Tests that ValidateBranchName accepts exactly the branch names git check-ref-format --branch
// accepts, so a caller can use it in place of running git.
package git_test

import (
	"os/exec"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ValidateBranchName", func() {
	It("agrees with git check-ref-format --branch", func() {
		dir := fixtureTempDir()
		for _, name := range []string{
			"main", "feature/apply-1", "gavel/1234abcd-5678abcd", "release-1.2", "ünïcode", "a@b",
			"a..b", "a/b.lock", "HEAD", "a b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", `a\b`, "a\tb", "a\x7fb",
			"x//y", "/x", "x/", "x.", ".x", "x/.y", "a@{b",
		} {
			err := exec.Command("git", "-C", dir, "check-ref-format", "--branch", name).Run()
			if err == nil {
				Expect(git.ValidateBranchName(name)).To(Succeed(), "git accepts %q", name)
			} else {
				Expect(git.ValidateBranchName(name)).NotTo(Succeed(), "git refuses %q", name)
			}
		}
	})

	It("refuses what git's check accepts only as shorthand, and a name git would read as an option", func() {
		// git check-ref-format --branch reads "@" as HEAD's branch; no branch is named "@".
		Expect(git.ValidateBranchName("@")).To(MatchError(ContainSubstring("reserved")))
		Expect(git.ValidateBranchName("-x")).To(MatchError(ContainSubstring(`must not begin with "-"`)))
	})
})
