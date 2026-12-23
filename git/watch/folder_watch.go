package watch

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/flanksource/commons-db/git"
	"github.com/fsnotify/fsnotify"
)

// folderWatch watches the visible folders of a checkout one by one, for a
// system whose file events are not recursive. An ignored folder costs nothing.
type folderWatch struct {
	watch   *worktreeWatch
	watcher *fsnotify.Watcher
	done    chan struct{}

	mu sync.Mutex
	// watched is false for a folder whose watch may be of one it replaced.
	watched map[string]bool
}

func newFolderWatch(watch *worktreeWatch) (*folderWatch, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("start file events: %w", err)
	}
	folders := &folderWatch{watch: watch, watcher: watcher, done: make(chan struct{}), watched: map[string]bool{}}
	go folders.run()
	return folders, nil
}

func (f *folderWatch) run() {
	defer close(f.done)
	for {
		select {
		case event, open := <-f.watcher.Events:
			if !open {
				return
			}
			f.changed(event)
		case err, open := <-f.watcher.Errors:
			if !open {
				return
			}
			f.failed(err)
		}
	}
}

func (f *folderWatch) failed(err error) {
	if !errors.Is(err, fsnotify.ErrEventOverflow) {
		f.watch.report([]git.WorktreeChange{{Path: ".", Err: err}})
		return
	}
	// A lost event may be of a folder removed and made again.
	f.mu.Lock()
	for name := range f.watched {
		f.watched[name] = false
	}
	f.mu.Unlock()
	f.watch.report([]git.WorktreeChange{{Path: ".", Lost: true}})
}

func (f *folderWatch) changed(event fsnotify.Event) {
	name, ok := f.watch.relative(event.Name)
	if !ok || event.Op == fsnotify.Chmod {
		return
	}
	if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
		// The watch went with the folder: one made again under its name needs
		// a new one.
		f.mu.Lock()
		delete(f.watched, name)
		f.mu.Unlock()
	}
	f.watch.report([]git.WorktreeChange{{Path: name}})
}

// cover watches exactly folders and reports whether any is new, since a change
// in it may have come before its watch.
func (f *folderWatch) cover(folders []string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	wanted := make(map[string]bool, len(folders))
	added := false
	for _, name := range folders {
		wanted[name] = true
		if f.watched[name] {
			continue
		}
		err := f.watcher.Add(f.absolute(name))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			// Removed, or made a file, since it was listed: listing again
			// settles it.
			added = true
			continue
		}
		if err != nil {
			return false, fmt.Errorf("watch folder %q (the system may limit watches, as fs.inotify.max_user_watches does): %w", name, err)
		}
		f.watched[name], added = true, true
	}
	for name := range f.watched {
		if wanted[name] {
			continue
		}
		delete(f.watched, name)
		if err := f.watcher.Remove(f.absolute(name)); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
			return false, fmt.Errorf("stop watching folder %q: %w", name, err)
		}
	}
	return added, nil
}

func (f *folderWatch) absolute(name string) string {
	return filepath.Join(f.watch.root, filepath.FromSlash(name))
}

func (f *folderWatch) close() error {
	err := f.watcher.Close()
	<-f.done
	return err
}
