package watch

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/gittest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Watcher of a visible filesystem", func() {
	var root string
	run := func(ctx context.Context, args ...string) {
		GinkgoHelper()
		_, err := gittest.Run(ctx, gittest.Options{Directory: root, Args: args})
		Expect(err).NotTo(HaveOccurred())
	}
	write := func(name, content string) {
		GinkgoHelper()
		path := filepath.Join(root, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o644)).To(Succeed())
	}
	BeforeEach(func(ctx SpecContext) {
		parent, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		root = filepath.Join(parent, "checkout")
		Expect(os.Mkdir(root, 0o755)).To(Succeed())
		Expect(gittest.Init(ctx, root)).To(Succeed())
		write(".gitignore", "build/\n*.log\n")
		write("docs/guide.md", "guide")
		write("tracked.log", "tracked")
		write("build/out.md", "out")
		run(ctx, "add", "--force", ".gitignore", "docs", "tracked.log")
		run(ctx, "commit", "--quiet", "--message", "fixture")
	})

	// follow collects what a subscriber is told, by path.
	follow := func(ctx context.Context, chosen source) (func() map[string]git.VisibleOp, *git.VisibleFilesystem) {
		GinkgoHelper()
		if chosen == sourceStream && !Available {
			Skip("this build cannot watch folders recursively")
		}
		watcher := New(Options{PollInterval: 200 * time.Millisecond})
		watcher.source = chosen
		visible, err := git.OpenVisibleFilesystem(ctx, git.VisibleOptions{Directory: root}, git.WithWatcher(watcher))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(visible.Close)
		events, err := visible.Subscribe(ctx)
		Expect(err).NotTo(HaveOccurred())
		return func() map[string]git.VisibleOp {
			told := map[string]git.VisibleOp{}
			for {
				select {
				case batch, open := <-events:
					if !open {
						return told
					}
					for _, event := range batch {
						told[event.Path] = event.Op
					}
				default:
					return told
				}
			}
		}, visible
	}

	DescribeTable("follows files, ignore rules, the index and new folders", func(ctx SpecContext, chosen source) {
		told, visible := follow(ctx, chosen)
		soon := func(path string, op git.VisibleOp) {
			GinkgoHelper()
			Eventually(told).WithTimeout(20 * time.Second).WithPolling(20 * time.Millisecond).Should(HaveKeyWithValue(path, op))
		}

		write("docs/guide.md", "a longer guide")
		soon("docs/guide.md", git.VisibleChanged)

		Expect(os.MkdirAll(filepath.Join(root, "new", "deeper"), 0o755)).To(Succeed())
		time.Sleep(time.Second)
		write("new/deeper/page.md", "page")
		soon("new/deeper/page.md", git.VisibleCreated)

		Expect(os.Rename(filepath.Join(root, "new", "deeper"), filepath.Join(root, "new", "renamed"))).To(Succeed())
		soon("new/renamed/page.md", git.VisibleCreated)
		write("new/renamed/page.md", "a longer page")
		soon("new/renamed/page.md", git.VisibleChanged)

		write(".git/info/exclude", "/new/\n")
		soon("new/renamed/page.md", git.VisibleRemoved)

		run(ctx, "rm", "--quiet", "--cached", "tracked.log")
		soon("tracked.log", git.VisibleRemoved)

		write("build/out.md", "a longer out")
		write("build/deeper/more.md", "more")
		Consistently(told).WithTimeout(time.Second).Should(BeEmpty())
		Expect(visible.Err()).NotTo(HaveOccurred())
	},
		Entry("with a recursive stream", sourceStream),
		Entry("with a watch per folder", sourceFolders),
		Entry("by polling", sourcePoll),
	)

	It("follows the rules of a nested repository", func(ctx SpecContext) {
		told, _ := follow(ctx, "")
		nested := filepath.Join(root, "nested")
		Expect(os.Mkdir(nested, 0o755)).To(Succeed())
		Expect(gittest.Init(ctx, nested)).To(Succeed())
		write("nested/page.md", "page")
		Eventually(told).WithTimeout(20 * time.Second).Should(HaveKeyWithValue("nested/page.md", git.VisibleCreated))

		write("nested/.git/info/exclude", "page.md\n")

		Eventually(told).WithTimeout(20 * time.Second).Should(HaveKeyWithValue("nested/page.md", git.VisibleRemoved))
	})

	It("stops with an error when the checkout is moved away", func(ctx SpecContext) {
		_, visible := follow(ctx, "")

		Expect(os.Rename(root, root+"-moved")).To(Succeed())

		Eventually(visible.Err).WithTimeout(20 * time.Second).Should(MatchError(os.ErrNotExist))
	})
})
