package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrNotWatched is returned by Subscribe on a filesystem opened without WithWatcher.
var ErrNotWatched = errors.New("visible filesystem is a snapshot: open it with a watcher to subscribe")

const (
	// VisibleEventBuffer is how many batches a subscriber may leave unread
	// before they are replaced by one rescan.
	VisibleEventBuffer = 16
	// visibleSettle gathers a burst of changes into one listing.
	visibleSettle = 100 * time.Millisecond
	// maxPendingChanges bounds the changes gathered, and maxIgnoredPaths the
	// ignored paths remembered between listings.
	maxPendingChanges = 4096
	maxIgnoredPaths   = 4096
)

// WorktreeChange is something a WorktreeWatcher saw.
type WorktreeChange struct {
	// Path is the changed file, or the folder something changed in, relative
	// to the watched root and slash separated.
	Path string
	// Relist means what Git shows may differ anywhere: an index or an ignore
	// rule changed, or the watcher cannot tell which path did.
	Relist bool
	// Lost means changes went unreported.
	Lost bool
	// Err means the watcher stopped.
	Err error
}

// WorktreeScope is what a listing found to watch, relative to the root.
type WorktreeScope struct {
	// Repositories are the checkout, ".", and the repositories nested in it.
	Repositories []string
	// Files are the user's Git configuration and ignore files, by absolute
	// path, as they were before the listing; a missing one's state is nil.
	Files map[string]fs.FileInfo
	// Directories lists the folders Git does not ignore, empty ones included,
	// and the ignored ones that a subscribed view's overrides reveal.
	// It reads each of them, so only a watcher that needs them calls it.
	Directories func(context.Context) ([]string, error)
}

// WorktreeWatcher reports changes in a checkout. commons-db/git/watch
// implements it; this package only names it, so a program that never watches
// does not build a file-event library.
type WorktreeWatcher interface {
	// WatchWorktree starts reporting the changes under root, an absolute path
	// without symlinks. report never blocks. What is under a .git is not
	// reported except as Relist.
	WatchWorktree(ctx context.Context, root string, report func([]WorktreeChange)) (WorktreeWatch, error)
}

// WorktreeWatch is a running watch of one checkout.
type WorktreeWatch interface {
	// Cover tells the watch what the latest listing found. It returns true when
	// it began to watch something that may have changed since that listing.
	Cover(ctx context.Context, scope WorktreeScope) (bool, error)
	// Close stops the watch and waits for it.
	Close() error
}

// WithWatcher keeps the listing current with what watcher reports.
func WithWatcher(watcher WorktreeWatcher) VisibleOption {
	return func(settings *visibleSettings) { settings.watcher = watcher }
}

// VisibleOp is what happened to a visible path.
type VisibleOp string

const (
	VisibleCreated VisibleOp = "created"
	VisibleChanged VisibleOp = "changed"
	VisibleRemoved VisibleOp = "removed"
	// VisibleRescan means events were lost: anything may have changed.
	VisibleRescan VisibleOp = "rescan"
	// VisibleError means watching stopped; it is the last event.
	VisibleError VisibleOp = "error"
)

// VisibleEvent is a change to a visible file. A file that a new ignore rule
// hides is removed and one it shows is created; folders have no events.
type VisibleEvent struct {
	// Path is relative to the subscribed view; "." for a rescan or an error.
	Path string
	Op   VisibleOp
	Err  error
}

// visibleFollower keeps a checkout's listing current. Its goroutine alone
// replaces the listing.
type visibleFollower struct {
	checkout *visibleCheckout
	lister   *visibleLister
	watch    WorktreeWatch
	ctx      context.Context
	cancel   context.CancelCauseFunc
	done     chan struct{}
	closeErr error
	// ignored are paths found to be ignored since the last listing.
	ignored map[string]bool

	mu      sync.Mutex
	pending []WorktreeChange
	signal  chan struct{}

	// subscriptions is guarded by checkout.mu.
	subscriptions map[*visibleSubscription]struct{}
}

// follow starts watching before it lists, so no change falls between the two.
func (c *visibleCheckout) follow(ctx context.Context, watcher WorktreeWatcher) error {
	ctx, cancel := context.WithCancelCause(ctx)
	follower := &visibleFollower{
		checkout: c, lister: &visibleLister{directory: c.directory, followed: true, settings: map[string]ignoreSettings{}},
		ctx: ctx, cancel: cancel, done: make(chan struct{}), ignored: map[string]bool{},
		signal: make(chan struct{}, 1), subscriptions: map[*visibleSubscription]struct{}{},
	}
	var err error
	if follower.watch, err = watcher.WatchWorktree(ctx, c.directory, follower.report); err != nil {
		cancel(err)
		return fmt.Errorf("watch %q: %w", c.directory, err)
	}
	if c.listing, _, err = follower.read(nil, true); err != nil {
		cancel(err)
		return errors.Join(err, follower.watch.Close())
	}
	c.follower = follower
	go follower.run()
	return nil
}

func (f *visibleFollower) report(changes []WorktreeChange) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = append(f.pending, changes...)
	if len(f.pending) > maxPendingChanges {
		merged := WorktreeChange{Path: ".", Relist: true}
		for _, change := range f.pending {
			merged.Lost = merged.Lost || change.Lost
			merged.Err = errors.Join(merged.Err, change.Err)
		}
		f.pending = []WorktreeChange{merged}
	}
	select {
	case f.signal <- struct{}{}:
	default:
	}
}

func (f *visibleFollower) take() []WorktreeChange {
	f.mu.Lock()
	defer f.mu.Unlock()
	changes := f.pending
	f.pending = nil
	return changes
}

func (f *visibleFollower) stop() error {
	f.cancel(fs.ErrClosed)
	<-f.done
	return f.closeErr
}

func (f *visibleFollower) run() {
	defer close(f.done)
	f.end(f.loop())
	f.closeErr = f.watch.Close()
}

// loop applies the reported changes until the context ends or watching fails.
func (f *visibleFollower) loop() error {
	for {
		select {
		case <-f.ctx.Done():
			return context.Cause(f.ctx)
		case <-f.signal:
		}
		select {
		case <-f.ctx.Done():
			return context.Cause(f.ctx)
		case <-time.After(visibleSettle):
		}
		if err := f.apply(f.take()); err != nil {
			if f.ctx.Err() != nil {
				return context.Cause(f.ctx)
			}
			return err
		}
	}
}

// end records why the listing is no longer kept current and closes the
// subscriptions, telling them first unless the filesystem was asked to stop.
func (f *visibleFollower) end(reason error) {
	f.checkout.mu.Lock()
	defer f.checkout.mu.Unlock()
	f.checkout.err = reason
	for subscription := range f.subscriptions {
		if f.ctx.Err() == nil {
			subscription.send([]VisibleEvent{{Path: ".", Op: VisibleError, Err: reason}})
		}
		f.unsubscribe(subscription)
	}
	f.cancel(reason)
}

func (f *visibleFollower) apply(changes []WorktreeChange) error {
	var lost, relist bool
	var paths []string
	for _, change := range changes {
		if change.Err != nil {
			return change.Err
		}
		lost, relist = lost || change.Lost, relist || change.Lost || change.Relist
		paths = append(paths, change.Path)
	}
	before, err := f.checkout.current()
	if err != nil {
		return err
	}
	if relist {
		f.lister.forget()
	}
	after, revealed, err := f.read(before, relist || f.relevant(before, paths))
	if err != nil {
		return err
	}
	f.publish(before, after, revealed, lost)
	return nil
}

// read lists the checkout again if asked to, rereads what the subscribed views
// reveal, and has the watch cover both.
func (f *visibleFollower) read(listing *visibleTree, relist bool) (*visibleTree, map[*VisibleFilesystem]*visibleTree, error) {
	for {
		if relist {
			var err error
			if listing, err = f.lister.list(f.ctx); err != nil {
				return nil, nil, err
			}
			clear(f.ignored)
		}
		revealed, err := f.revealed(listing)
		if err != nil {
			return nil, nil, err
		}
		if !relist && len(revealed) == 0 {
			return listing, nil, nil
		}
		again, err := f.watch.Cover(f.ctx, WorktreeScope{
			Repositories: sortedKeys(listing.repositories),
			Files:        listing.files,
			Directories:  func(ctx context.Context) ([]string, error) { return f.folders(ctx, listing, revealed) },
		})
		if err != nil {
			return nil, nil, fmt.Errorf("watch %q: %w", f.checkout.directory, err)
		}
		if !again {
			return listing, revealed, nil
		}
		relist = true
	}
}

// relevant reports whether a change at one of paths can alter the listing. One
// Git does not list and ignores cannot: neither can one that is gone.
func (f *visibleFollower) relevant(listing *visibleTree, paths []string) bool {
	var unknown []string
	for _, name := range paths {
		if _, listed := listing.nodes[name]; listed || name == "." || !fs.ValidPath(name) {
			return true
		}
		if _, err := f.checkout.root.Lstat(filepath.FromSlash(name)); !missing(err) {
			unknown = append(unknown, name)
		}
	}
	// The outermost unlisted folder first: once node_modules is known to be
	// ignored, nothing in it needs asking about.
	for _, pick := range []func(string) string{listing.outermostUnlisted, func(name string) string { return name }} {
		unknown = slices.DeleteFunc(unknown, f.withinIgnored)
		picked := make([]string, 0, len(unknown))
		for _, name := range unknown {
			picked = append(picked, pick(name))
		}
		ignored, err := f.ignoredAmong(f.ctx, listing, picked)
		if err != nil {
			// Git cannot say, as for a path that vanished meanwhile: listing is
			// always right, and reports a git that does not work.
			return true
		}
		if len(f.ignored) > maxIgnoredPaths {
			clear(f.ignored)
		}
		for name := range ignored {
			f.ignored[name] = true
		}
	}
	return slices.ContainsFunc(unknown, func(name string) bool { return !f.withinIgnored(name) })
}

func (t *visibleTree) outermostUnlisted(name string) string {
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		if _, listed := t.nodes[parent]; listed {
			break
		}
		name = parent
	}
	return name
}

func (f *visibleFollower) withinIgnored(name string) bool {
	for ; name != "."; name = path.Dir(name) {
		if f.ignored[name] {
			return true
		}
	}
	return false
}

// ignoredAmong asks each repository, once, which of names its rules hide.
func (f *visibleFollower) ignoredAmong(ctx context.Context, listing *visibleTree, names []string) (map[string]bool, error) {
	slices.Sort(names)
	byRepository := map[string][]VisibilityPath{}
	for _, name := range slices.Compact(names) {
		repository := listing.repositoryOf(path.Dir(name))
		info, err := f.checkout.root.Lstat(filepath.FromSlash(name))
		if missing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		relative := strings.TrimPrefix(name, repository+"/")
		byRepository[repository] = append(byRepository[repository], VisibilityPath{Path: relative, Directory: info.IsDir()})
	}
	ignored := map[string]bool{}
	for repository, paths := range byRepository {
		directory := filepath.Join(f.checkout.directory, filepath.FromSlash(repository))
		checked, err := CheckVisibility(ctx, VisibilityOptions{Directory: directory, Paths: paths})
		if err != nil {
			return nil, err
		}
		for _, result := range checked {
			if !result.Visible {
				ignored[path.Join(repository, result.Path)] = true
			}
		}
	}
	return ignored, nil
}

// folders are the listed folders and those Git lists nothing in without
// ignoring them, where the next file may appear, with the ignored folders each
// view reveals and its own, which may be one of them.
func (f *visibleFollower) folders(ctx context.Context, listing *visibleTree, revealed map[*VisibleFilesystem]*visibleTree) ([]string, error) {
	folders := map[string]bool{".": true}
	frontier := []string{"."}
	for name, node := range listing.nodes {
		if node.info.IsDir() {
			folders[name] = true
			frontier = append(frontier, name)
		}
	}
	for len(frontier) > 0 {
		var unlisted []string
		for _, folder := range frontier {
			children, err := fs.ReadDir(f.checkout.root.FS(), folder)
			if err != nil && !missing(err) {
				return nil, err
			}
			for _, child := range children {
				if name := path.Join(folder, child.Name()); child.IsDir() && child.Name() != ".git" && fs.ValidPath(name) && !folders[name] {
					unlisted = append(unlisted, name)
				}
			}
		}
		ignored, err := f.ignoredAmong(ctx, listing, unlisted)
		if err != nil {
			return nil, err
		}
		frontier = slices.DeleteFunc(unlisted, func(name string) bool { return ignored[name] })
		for _, name := range frontier {
			folders[name] = true
		}
	}
	for view, tree := range revealed {
		if info, err := f.checkout.lstat(view.base); err == nil && info.IsDir() {
			folders[view.base] = true
		} else if err != nil && !missing(err) {
			return nil, err
		}
		for name, node := range tree.nodes {
			if node.info.IsDir() {
				folders[name] = true
			}
		}
	}
	return sortedKeys(folders), nil
}
