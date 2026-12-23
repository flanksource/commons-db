package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/git"
)

// DefaultPollInterval is how often a checkout no file events reach is compared
// with its last fingerprint.
const DefaultPollInterval = 3 * time.Second

// Options configures New.
type Options struct {
	// PollInterval is DefaultPollInterval when zero.
	PollInterval time.Duration
}

// Watcher watches the checkout of a git.VisibleFilesystem: with a recursive
// stream on macOS, with a watch per visible folder on Linux, and by polling
// git.WorktreeFingerprint where neither is available, as on a network volume or
// in a macOS build without cgo. Polling does not see a change to an ignored
// file that an override reveals.
type Watcher struct {
	interval time.Duration
	// source is chosen for each checkout when empty.
	source source
}

type source string

const (
	sourceStream  source = "stream"
	sourceFolders source = "folders"
	sourcePoll    source = "poll"
)

var _ git.WorktreeWatcher = (*Watcher)(nil)

// New returns a Watcher, which holds nothing until it is given a checkout.
func New(options Options) *Watcher {
	if options.PollInterval == 0 {
		options.PollInterval = DefaultPollInterval
	}
	return &Watcher{interval: options.PollInterval}
}

// worktreeWatch is a running watch. Its report func never blocks.
type worktreeWatch struct {
	root   string
	info   os.FileInfo
	report func([]git.WorktreeChange)
	cancel context.CancelFunc
	tasks  sync.WaitGroup
	// folders is set by sourceFolders, closeSource by both event sources.
	folders     *folderWatch
	closeSource func() error

	mu sync.Mutex
	// repositories are the visibility stamps of each repository by its path
	// relative to root; nil when polling, whose fingerprint covers them.
	repositories map[string]Stamps
	// files are the stamps of the user's Git files, by absolute path.
	files Stamps
}

// WatchWorktree implements git.WorktreeWatcher.
func (w *Watcher) WatchWorktree(ctx context.Context, root string, report func([]git.WorktreeChange)) (git.WorktreeWatch, error) {
	chosen, err := w.sourceFor(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	watch := &worktreeWatch{root: root, info: info, report: report, cancel: cancel, closeSource: func() error { return nil }}
	if chosen == sourcePoll {
		before, err := git.WorktreeFingerprint(ctx, root)
		if err != nil {
			cancel()
			return nil, err
		}
		watch.tasks.Go(func() { watch.poll(ctx, before, w.interval) })
		return watch, nil
	}
	stamps, err := stampVisibility(root)
	if err == nil {
		watch.repositories = map[string]Stamps{".": stamps}
		err = watch.startEvents(chosen)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	watch.tasks.Go(func() { watch.checkMetadata(ctx) })
	return watch, nil
}

func (w *Watcher) sourceFor(root string) (source, error) {
	if w.source != "" {
		return w.source, nil
	}
	if !Available && runtime.GOOS != "linux" {
		return sourcePoll, nil
	}
	local, err := LocalVolume(root)
	switch {
	case err != nil:
		return "", err
	case !local:
		return sourcePoll, nil
	case Available:
		return sourceStream, nil
	}
	return sourceFolders, nil
}

func (w *worktreeWatch) startEvents(chosen source) error {
	if chosen == sourceStream {
		stop, err := StartStream([]string{w.root}, w.streamed)
		if err != nil {
			return err
		}
		w.closeSource = func() error { stop(); return nil }
		return nil
	}
	folders, err := newFolderWatch(w)
	if err != nil {
		return err
	}
	w.folders, w.closeSource = folders, folders.close
	return nil
}

// streamed reports the stream's events in the checkout.
func (w *worktreeWatch) streamed(events []Event) {
	var changes []git.WorktreeChange
	for _, event := range events {
		if event.Rescan {
			if Within(event.Path, w.root) || Within(w.root, event.Path) {
				changes = append(changes, git.WorktreeChange{Path: ".", Lost: true})
			}
			continue
		}
		if name, ok := w.relative(event.Path); ok {
			changes = append(changes, git.WorktreeChange{Path: name})
		}
	}
	w.send(changes)
}

func (w *worktreeWatch) send(changes []git.WorktreeChange) {
	if len(changes) > 0 {
		w.report(changes)
	}
}

// relative is path as a git.WorktreeChange names it; false for a path outside
// the checkout or in Git's metadata, which checkMetadata covers.
func (w *worktreeWatch) relative(path string) (string, bool) {
	if !Within(path, w.root) {
		return "", false
	}
	name := filepath.ToSlash(strings.TrimPrefix(path[len(w.root):], string(filepath.Separator)))
	if name == "" {
		return ".", true
	}
	return name, !slices.Contains(strings.Split(name, "/"), ".git")
}

// checkMetadata reports a changed index or ignore rule, and stops the watch
// when the checkout is no longer the folder it was started on.
func (w *worktreeWatch) checkMetadata(ctx context.Context) {
	ticker := time.NewTicker(MetadataInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		changed, err := w.restamp()
		if err != nil {
			w.report([]git.WorktreeChange{{Path: ".", Err: err}})
			return
		}
		if changed {
			w.report([]git.WorktreeChange{{Path: ".", Relist: true}})
		}
	}
}

// checkRoot fails when the checkout is no longer the folder the watch was
// started on.
func (w *worktreeWatch) checkRoot() error {
	info, err := os.Stat(w.root)
	if err != nil {
		return fmt.Errorf("watched checkout: %w", err)
	}
	if !os.SameFile(w.info, info) {
		return fmt.Errorf("watched checkout %s was replaced by another folder", w.root)
	}
	return nil
}

func (w *worktreeWatch) restamp() (bool, error) {
	if err := w.checkRoot(); err != nil {
		return false, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	files := make(Stamps, len(w.files))
	for path := range w.files {
		if err := files.add(path, path); err != nil {
			return false, err
		}
	}
	changed := len(w.files.Changed(files)) > 0
	w.files = files
	for repository, before := range w.repositories {
		after, err := stampVisibility(filepath.Join(w.root, filepath.FromSlash(repository)))
		if err != nil {
			return false, err
		}
		changed = changed || len(before.Changed(after)) > 0
		w.repositories[repository] = after
	}
	return changed, nil
}

// Cover implements git.WorktreeWatch.
func (w *worktreeWatch) Cover(ctx context.Context, scope git.WorktreeScope) (bool, error) {
	again, err := w.coverRepositories(scope)
	if err != nil || w.folders == nil {
		return again, err
	}
	folders, err := scope.Directories(ctx)
	if err != nil {
		return false, err
	}
	added, err := w.folders.cover(folders)
	return again || added, err
}

func (w *worktreeWatch) coverRepositories(scope git.WorktreeScope) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.repositories == nil {
		return false, nil
	}
	// As they were before the listing, so a change since is still noticed.
	w.files = scope.Files
	added := false
	for _, name := range scope.Repositories {
		if _, known := w.repositories[name]; known {
			continue
		}
		stamps, err := stampVisibility(filepath.Join(w.root, filepath.FromSlash(name)))
		if err != nil {
			return false, err
		}
		w.repositories[name], added = stamps, true
	}
	for name := range w.repositories {
		if !slices.Contains(scope.Repositories, name) {
			delete(w.repositories, name)
		}
	}
	return added, nil
}

// poll reports a changed fingerprint, which does not say what changed.
func (w *worktreeWatch) poll(ctx context.Context, before git.Fingerprint, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var after git.Fingerprint
		err := w.checkRoot()
		if err == nil {
			after, err = git.WorktreeFingerprint(ctx, w.root)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.report([]git.WorktreeChange{{Path: ".", Err: err}})
			return
		}
		if after != before {
			w.report([]git.WorktreeChange{{Path: ".", Relist: true}})
		}
		before = after
	}
}

// Close implements git.WorktreeWatch.
func (w *worktreeWatch) Close() error {
	w.cancel()
	err := w.closeSource()
	w.tasks.Wait()
	return err
}
