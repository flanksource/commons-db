package shell

import (
	"os"
	"path/filepath"

	dbcontext "github.com/flanksource/commons-db/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a checkout that names only a worktree", func() {
	var (
		ctx    dbcontext.Context
		source string
	)

	BeforeEach(func() {
		dir, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		source = filepath.Join(dir, "source")
		Expect(os.Mkdir(source, 0o700)).To(Succeed())
		ctx = dbcontext.New()
		for _, args := range [][]string{
			{"init", "-q", "-b", "main"},
			{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "seed"},
		} {
			_, err := gitOutput(ctx, source, args...)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	prepare := func(checkout Checkout) *SetupResult {
		GinkgoHelper()
		setup, err := Setup{Checkout: &checkout}.Resolve(source)
		Expect(err).NotTo(HaveOccurred())
		result, err := Prepare(ctx, &setup)
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	It("uses the process directory when Prepare is called without Resolve", func() {
		GinkgoT().Chdir(source)
		result, err := Prepare(ctx, &Setup{Checkout: &Checkout{Worktree: &Worktree{Mode: WorktreeNew}}})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(result.Cleanup)
		Expect(result.Workspace).NotTo(BeNil())
		Expect(result.Workspace.Source).To(Equal(source))
		Expect(result.Cwd).NotTo(Equal(source))
		Expect(result.Cwd).To(BeADirectory())
	})

	It("creates the worktree from the setup's directory", func() {
		result := prepare(Checkout{Worktree: &Worktree{Mode: WorktreeNew}})

		Expect(result.Workspace).NotTo(BeNil())
		Expect(result.Workspace.Source).To(Equal(source))
		Expect(result.Cwd).NotTo(Equal(source))
		Expect(result.Cwd).To(BeADirectory())

		Expect(result.Cleanup()).To(Succeed())
		Expect(result.Cwd).NotTo(BeADirectory())
		Expect(filepath.Join(source, ".git")).To(BeADirectory())
	})

	It("checks nothing out when the checkout is explicitly none", func() {
		result := prepare(Checkout{Mode: CheckoutNone, Worktree: &Worktree{Mode: WorktreeNew}})

		Expect(result.Workspace).To(BeNil())
		Expect(result.Cwd).To(Equal(source))
	})

	It("checks nothing out for an existing worktree without a path", func() {
		result := prepare(Checkout{Worktree: &Worktree{Mode: WorktreeExisting}})

		Expect(result.Workspace).To(BeNil())
	})

	It("checks nothing out when the worktree is none", func() {
		result := prepare(Checkout{Worktree: &Worktree{Mode: WorktreeNone}})

		Expect(result.Workspace).To(BeNil())
		Expect(result.Cwd).To(Equal(source))
	})
})
