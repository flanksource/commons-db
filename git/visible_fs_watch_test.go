package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptedWatcher reports the changes a spec tells it to.
type scriptedWatcher struct {
	report func([]git.WorktreeChange)
	mu     sync.Mutex
	scopes []git.WorktreeScope
	closed bool
}

func (w *scriptedWatcher) WatchWorktree(_ context.Context, _ string, report func([]git.WorktreeChange)) (git.WorktreeWatch, error) {
	w.report = report
	return w, nil
}

func (w *scriptedWatcher) Cover(_ context.Context, scope git.WorktreeScope) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.scopes = append(w.scopes, scope)
	return false, nil
}

func (w *scriptedWatcher) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return nil
}

func (w *scriptedWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func (w *scriptedWatcher) changed(paths ...string) {
	for _, path := range paths {
		w.report([]git.WorktreeChange{{Path: path}})
	}
}

var _ = Describe("Watched visible filesystem", func() {
	const wait = 10 * time.Second
	open := func(ctx context.Context, root string) (*git.VisibleFilesystem, *scriptedWatcher) {
		GinkgoHelper()
		watcher := &scriptedWatcher{}
		visible, err := git.OpenVisibleFilesystem(ctx, git.VisibleOptions{Directory: root}, git.WithWatcher(watcher))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(visible.Close)
		return visible, watcher
	}
	subscribe := func(ctx context.Context, visible *git.VisibleFilesystem) <-chan []git.VisibleEvent {
		GinkgoHelper()
		events, err := visible.Subscribe(ctx)
		Expect(err).NotTo(HaveOccurred())
		return events
	}

	It("relists once for a burst of changes and reports each file created, changed and removed", func(ctx SpecContext) {
		root := visibleFixture()
		visible, watcher := open(ctx, root)
		events := subscribe(ctx, visible)
		log := argvRecorder()

		writeFixtureFile(root, "docs/a.md", "a longer text\n")
		writeFixtureFiles(root, "docs/new/created.md")
		Expect(os.Remove(filepath.Join(root, "guide.md"))).To(Succeed())
		watcher.changed("docs", "docs/new", ".", "docs")

		Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{
			{Path: "docs/a.md", Op: git.VisibleChanged},
			{Path: "docs/new/created.md", Op: git.VisibleCreated},
			{Path: "guide.md", Op: git.VisibleRemoved},
		})))
		Expect(lsFilesCalls(log)).To(Equal(1))
		Expect(filesIn(visible)).To(And(ContainElement("docs/new/created.md"), Not(ContainElement("guide.md"))))
	})

	It("drops changes in ignored folders without relisting", func(ctx SpecContext) {
		root := visibleFixture()
		visible, watcher := open(ctx, root)
		events := subscribe(ctx, visible)
		log := argvRecorder()

		writeFixtureFiles(root, "private/sub/more/output.md")
		watcher.changed("private", "private/sub/more", "private/sub/more/output.md", "docs/c.draft.md")

		Consistently(events).WithTimeout(time.Second).ShouldNot(Receive())
		Expect(lsFilesCalls(log)).To(BeZero())
	})

	It("reports the files a changed ignore rule hides", func(ctx SpecContext) {
		root := visibleFixture()
		visible, watcher := open(ctx, root)
		events := subscribe(ctx, visible)

		writeFixtureFile(root, ".git/info/exclude", "/docs/deep\n")
		watcher.report([]git.WorktreeChange{{Path: ".", Relist: true}})

		Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{{Path: "docs/deep/b.md", Op: git.VisibleRemoved}})))
	})

	It("reports to a folder's view its own files, by their path in it", func(ctx SpecContext) {
		root := visibleFixture()
		visible, watcher := open(ctx, root)
		docs, err := visible.Sub(ctx, "docs", []string{"a.md", "!c.draft.md"})
		Expect(err).NotTo(HaveOccurred())
		events := subscribe(ctx, docs)

		writeFixtureFile(root, "docs/a.md", "hidden by an override\n")
		writeFixtureFile(root, "docs/deep/b.md", "changed text\n")
		writeFixtureFile(root, "docs/c.draft.md", "ignored but revealed\n")
		writeFixtureFile(root, "guide.md", "outside the folder\n")
		watcher.changed("docs", "docs/deep", ".")

		Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{
			{Path: "c.draft.md", Op: git.VisibleChanged}, {Path: "deep/b.md", Op: git.VisibleChanged},
		})))
		writeFixtureFile(root, "docs/c.draft.md", "revealed again\n")
		watcher.changed("docs/c.draft.md")
		Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{{Path: "c.draft.md", Op: git.VisibleChanged}})))
	})

	It("sends one rescan when events were lost, or in place of batches a subscriber left unread", func(ctx SpecContext) {
		root := visibleFixture()
		visible, watcher := open(ctx, root)
		events, slow := subscribe(ctx, visible), subscribe(ctx, visible)
		rescan := []git.VisibleEvent{{Path: ".", Op: git.VisibleRescan}}

		watcher.report([]git.WorktreeChange{{Path: "docs", Lost: true}})
		Eventually(events).WithTimeout(wait).Should(Receive(Equal(rescan)))
		Eventually(slow).WithTimeout(wait).Should(Receive(Equal(rescan)))

		for index := range git.VisibleEventBuffer + 1 {
			writeFixtureFile(root, "guide.md", string(make([]byte, index)))
			watcher.changed("guide.md")
			Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{{Path: "guide.md", Op: git.VisibleChanged}})))
		}
		Eventually(slow).WithTimeout(wait).Should(Receive(Equal(rescan)))
		Expect(slow).NotTo(Receive())
	})

	It("reports why watching stopped, closes and refuses to serve a listing nothing updates", func(ctx SpecContext) {
		visible, watcher := open(ctx, visibleFixture())
		events := subscribe(ctx, visible)
		failure := errors.New("volume unmounted")

		watcher.report([]git.WorktreeChange{{Err: failure}})

		Eventually(events).WithTimeout(wait).Should(Receive(Equal([]git.VisibleEvent{{Path: ".", Op: git.VisibleError, Err: failure}})))
		Eventually(events).Should(BeClosed())
		Expect(visible.Err()).To(MatchError(failure))
		_, err := visible.ReadDir(".")
		Expect(err).To(MatchError(failure))
		_, err = visible.Subscribe(ctx)
		Expect(err).To(MatchError(failure))
		Eventually(watcher.isClosed).Should(BeTrue())
	})

	It("stops with its context, and a subscription with its own", func(ctx SpecContext) {
		lifetime, stop := context.WithCancel(ctx)
		defer stop()
		visible, _ := open(lifetime, visibleFixture())
		reading, unsubscribe := context.WithCancel(ctx)
		first, second := subscribe(reading, visible), subscribe(ctx, visible)

		unsubscribe()
		Eventually(first).Should(BeClosed())
		Consistently(second).WithTimeout(50 * time.Millisecond).ShouldNot(BeClosed())
		stop()

		Eventually(second).Should(BeClosed())
		Expect(visible.Err()).To(MatchError(context.Canceled))
	})

	It("gives a watcher that needs them the folders git lists nothing in", func(ctx SpecContext) {
		root := visibleFixture()
		Expect(os.MkdirAll(filepath.Join(root, "docs", "empty", "deeper"), 0o755)).To(Succeed())
		_, watcher := open(ctx, root)

		Expect(watcher.scopes).To(HaveLen(1))
		Expect(watcher.scopes[0].Repositories).To(Equal([]string{"."}))
		Expect(watcher.scopes[0].Directories(ctx)).To(Equal([]string{
			".", "dist", "docs", "docs/deep", "docs/empty", "docs/empty/deeper", "outputs", "outputs/logs",
		}))
	})
})
