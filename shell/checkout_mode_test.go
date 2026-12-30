package shell

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("Checkout mode inference", func(c *Checkout, local, relocates bool) {
	Expect(c.IsLocal()).To(Equal(local))
	Expect(c.Relocates()).To(Equal(relocates))
	Expect(c.toGitConnection("/repo") != nil).To(Equal(relocates))
},
	Entry("nil", (*Checkout)(nil), false, false),
	Entry("empty", &Checkout{}, false, false),
	Entry("disabled", &Checkout{Mode: CheckoutNone, URL: "https://example.com/x.git", Worktree: &Worktree{Mode: WorktreeNew}}, false, false),
	Entry("explicit local", &Checkout{Mode: CheckoutLocal}, true, true),
	Entry("explicit remote", &Checkout{Mode: CheckoutRemote, Path: "/repo"}, false, true),
	Entry("path", &Checkout{Path: "/repo"}, true, true),
	Entry("connection", &Checkout{Connection: "connection://repository"}, false, true),
	Entry("URL takes precedence over path", &Checkout{URL: "https://example.com/x.git", Path: "/repo"}, false, true),
	Entry("disabled worktree", &Checkout{Worktree: &Worktree{Mode: WorktreeNone}}, false, false),
	Entry("new worktree", &Checkout{Worktree: &Worktree{Mode: WorktreeNew}}, true, true),
	Entry("existing worktree", &Checkout{Worktree: &Worktree{Mode: WorktreeExisting, Path: "/work/wt"}}, true, true),
	Entry("missing existing path", &Checkout{Worktree: &Worktree{Mode: WorktreeExisting}}, false, false),
)
