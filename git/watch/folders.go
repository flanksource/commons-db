// Package watch reports changes in Git checkouts: file events in the working
// tree, and the few files under .git that move when refs, an index or an ignore
// rule change. New makes it the watcher of a git.VisibleFilesystem.
package watch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/flanksource/commons/logger"
)

// Event is a change the file-event stream reported at Path. Rescan means
// events were lost, so anything at or under Path may have changed; RootChanged
// means a watched folder itself was moved or replaced.
type Event struct {
	Path                string
	Rescan, RootChanged bool
}

// Folder is a folder the stream covers. Events name files by Resolved, which is
// not Path when a symlink leads to it.
type Folder struct {
	Path     string
	Resolved string
	Info     os.FileInfo // the directory at Resolved when the stream started
}

// Folders is one recursive file-event stream over a set of folders that
// changes. Its methods are for a single goroutine; deliver is called from
// another.
type Folders struct {
	deliver  func([]Event)
	wanted   []string
	watched  []Folder
	stop     func()
	observed map[string]os.FileInfo // last reported identity by Path, nil when the folder was missing
}

// NewFolders watches nothing until Replace.
func NewFolders(deliver func([]Event)) *Folders { return &Folders{deliver: deliver} }

// Wanted reports whether paths are the folders the last Replace asked for.
func (f *Folders) Wanted(paths []string) bool { return slices.Equal(paths, f.wanted) }

// Replace makes the stream cover paths and returns those it does: an FSEvents
// stream cannot be given new paths. The new stream starts before the old one is
// flushed and stopped, so a change is reported by at least one of them. When it
// cannot be started the old one keeps running.
func (f *Folders) Replace(paths []string) ([]Folder, error) {
	watched, resolved := resolveFolders(paths)
	var stop func()
	if len(resolved) > 0 {
		var err error
		if stop, err = StartStream(resolved, f.deliver); err != nil {
			return nil, err
		}
	}
	f.Close()
	f.wanted, f.watched, f.stop, f.observed = slices.Clone(paths), watched, stop, nil
	return slices.Clone(watched), nil
}

// Close stops the stream once it has delivered what it gathered.
func (f *Folders) Close() {
	if f.stop != nil {
		f.stop()
		f.stop = nil
	}
}

// resolveFolders resolves the folders a stream can cover, with the paths to
// give it. One that is gone has nothing to watch, and one on a volume that is
// not local reports no change another machine makes.
func resolveFolders(paths []string) ([]Folder, []string) {
	watched := make([]Folder, 0, len(paths))
	resolved := make([]string, 0, len(paths))
	for _, path := range paths {
		folder := Folder{Path: path}
		var err error
		if folder.Resolved, err = filepath.EvalSymlinks(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		local := false
		if err == nil {
			local, err = LocalVolume(folder.Resolved)
		}
		if err == nil {
			folder.Info, err = os.Stat(folder.Resolved)
		}
		if err != nil {
			logger.Warnf("no file events for %s: %v", path, err)
			continue
		}
		if !local {
			continue
		}
		watched = append(watched, folder)
		resolved = append(resolved, folder.Resolved)
	}
	return watched, resolved
}

// Moved reports changes to the identity of the watched folders, including
// disappearance and return while the stream is being replaced. The stream is
// not asked to watch the folders themselves (FSEvents' WatchRoot), which holds
// a descriptor on every ancestor of every watched path.
func (f *Folders) Moved() []Event {
	var moved []Event
	for _, folder := range f.watched {
		info, err := os.Stat(folder.Resolved)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			logger.Warnf("stat watched folder %s: %v", folder.Path, err)
		}
		previous, reported := f.observed[folder.Path]
		if !reported {
			previous = folder.Info
		}
		if (previous == nil && info == nil) || os.SameFile(previous, info) {
			continue
		}
		if f.observed == nil {
			f.observed = make(map[string]os.FileInfo)
		}
		f.observed[folder.Path] = info
		moved = append(moved, Event{Path: folder.Resolved, RootChanged: true})
	}
	return moved
}

// Reach is how much of a repository a change in one of its worktrees alters.
type Reach int

const (
	// ReachNone is a change under .git that Repository's metadata reports, such
	// as a moved ref, or that alters no status, such as a gc writing objects.
	ReachNone Reach = iota
	// ReachWorktree is a change to the worktree, or under .git/modules, where a
	// submodule's commits land.
	ReachWorktree
	// ReachRepository is a change under .git/info, whose exclude and
	// sparse-checkout patterns apply to every worktree of the repository.
	ReachRepository
)

// ReachOf is the reach of a change at path in worktree.
func ReachOf(worktree, path string) Reach {
	gitDir := filepath.Join(worktree, ".git")
	switch {
	case !Within(path, gitDir), Within(path, filepath.Join(gitDir, "modules")):
		return ReachWorktree
	case Within(path, filepath.Join(gitDir, "info")):
		return ReachRepository
	}
	return ReachNone
}

// Within reports whether path is root or below it, ignoring case: the usual
// macOS volume does, and the stream reports a file under the name on disk,
// which need not be the case Git recorded. On a case-sensitive volume a wrong
// match costs one scan that finds nothing.
func Within(path, root string) bool {
	if root == string(filepath.Separator) {
		return true
	}
	if len(path) < len(root) || !strings.EqualFold(path[:len(root)], root) {
		return false
	}
	return len(path) == len(root) || path[len(root)] == filepath.Separator
}
