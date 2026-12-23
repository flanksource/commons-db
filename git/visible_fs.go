package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// VisibleOptions selects the checkout OpenVisibleFilesystem serves.
type VisibleOptions struct {
	// Directory is the root of a checkout.
	Directory string
	// Overrides are ordered Git-style patterns relative to Directory, applied
	// after the native ignore rules: `pattern` hides, `!pattern` reveals.
	Overrides []string
}

// VisibleViewOptions selects a part of a VisibleFilesystem and what it shows.
type VisibleViewOptions struct {
	// Directory is the folder the view serves, relative to the checkout's root.
	Directory string
	Overrides []string
	// OverrideDirectory is the folder Overrides are relative to and apply
	// beneath, relative to the checkout's root; empty is the root.
	OverrideDirectory string
}

// VisibleFilesystem is a checkout as Git sees it: the tracked and unignored
// files on disk, each nested repository's by its own rules. It is the live
// counterpart of Tree, which serves a commit.
//
// One listing answers every directory read. Without WithWatcher it is a
// snapshot taken when the filesystem was opened; with it, the listing follows
// the disk. A path Git hides, a tracked file deleted on disk, a symlink and a
// name fs.FS cannot spell are fs.ErrNotExist, and a folder holding no visible
// file is not listed. Files are read through an os.Root, so no path leaves the
// checkout.
type VisibleFilesystem struct {
	checkout *visibleCheckout
	// base is the folder served, relative to the checkout's root.
	base  string
	rules overrideRules
	// revealed holds the ignored files the rules show and the folders leading
	// to them; checkout.mu guards it.
	revealed *visibleTree
}

var (
	_ fs.ReadDirFS  = (*VisibleFilesystem)(nil)
	_ fs.ReadFileFS = (*VisibleFilesystem)(nil)
	_ fs.StatFS     = (*VisibleFilesystem)(nil)
)

// visibleCheckout is what every view of one opened checkout shares.
type visibleCheckout struct {
	directory string
	root      *os.Root
	follower  *visibleFollower // nil for a snapshot

	mu sync.RWMutex
	// listing is replaced whole, never modified.
	listing *visibleTree
	// err is why the listing may no longer be served.
	err error
}

// VisibleOption configures OpenVisibleFilesystem.
type VisibleOption func(*visibleSettings)

type visibleSettings struct{ watcher WorktreeWatcher }

// OpenVisibleFilesystem lists the checkout rooted at options.Directory. ctx
// bounds the opening and, with WithWatcher, the watching: once it ends the
// filesystem fails every read. The caller closes the filesystem.
func OpenVisibleFilesystem(ctx context.Context, options VisibleOptions, configure ...VisibleOption) (*VisibleFilesystem, error) {
	var settings visibleSettings
	for _, option := range configure {
		option(&settings)
	}
	directory, err := canonicalDirectory(options.Directory)
	if err != nil {
		return nil, err
	}
	repository, err := repositoryRoot(ctx, directory)
	if err != nil {
		return nil, err
	}
	if repository != directory {
		return nil, fmt.Errorf("%q is not the root of its checkout, %q", directory, repository)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	checkout := &visibleCheckout{directory: directory, root: root}
	if settings.watcher != nil {
		err = checkout.follow(ctx, settings.watcher)
	} else {
		checkout.listing, err = listCheckout(ctx, directory)
	}
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	visible := &VisibleFilesystem{checkout: checkout, base: "."}
	view, err := visible.View(ctx, VisibleViewOptions{Directory: ".", Overrides: options.Overrides})
	if err != nil {
		return nil, errors.Join(err, visible.Close())
	}
	return view, nil
}

// Sub is folder's own view: paths in it, and its overrides, are relative to
// folder, itself relative to v.
func (v *VisibleFilesystem) Sub(ctx context.Context, folder string, overrides []string) (*VisibleFilesystem, error) {
	if !fs.ValidPath(folder) {
		return nil, &fs.PathError{Op: "sub", Path: folder, Err: fs.ErrInvalid}
	}
	folder = path.Join(v.base, folder)
	return v.View(ctx, VisibleViewOptions{Directory: folder, Overrides: overrides, OverrideDirectory: folder})
}

// View serves a folder of the checkout under its own overrides, from the same
// listing. The folder itself may be hidden or hold nothing visible; it must be
// a real directory. Overrides holding a `!pattern` cost one more git listing,
// of the ignored files; what they reveal is read now and followed only while
// the view has a subscriber.
func (v *VisibleFilesystem) View(ctx context.Context, options VisibleViewOptions) (*VisibleFilesystem, error) {
	rules, err := parseOverrides(options.Overrides, options.OverrideDirectory)
	if err != nil {
		return nil, err
	}
	if !fs.ValidPath(options.Directory) {
		return nil, &fs.PathError{Op: "view", Path: options.Directory, Err: fs.ErrInvalid}
	}
	checkout := v.checkout
	listing, err := checkout.current()
	if err != nil {
		return nil, err
	}
	if err := checkout.requireFolder(options.Directory); err != nil {
		return nil, &fs.PathError{Op: "view", Path: options.Directory, Err: err}
	}
	view := &VisibleFilesystem{checkout: checkout, base: options.Directory, rules: rules}
	view.revealed, err = view.reveal(ctx, listing)
	return view, err
}

// requireFolder fails unless folder is a directory reached without a symlink
// and outside Git's own metadata.
func (c *visibleCheckout) requireFolder(folder string) error {
	if gitMetadata(folder) {
		return fs.ErrNotExist
	}
	info, err := c.lstat(folder)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fs.ErrNotExist
	}
	if !info.IsDir() {
		return errors.New("not a directory")
	}
	return nil
}

// lstat inspects full on disk. One a symlink leads to is not there, even if the
// symlink replaced a folder since it was listed: os.Root would follow it to
// another file of the checkout, which Git may hide.
func (c *visibleCheckout) lstat(full string) (fs.FileInfo, error) {
	link, err := SymlinkedParent(c.directory, full)
	if err != nil {
		return nil, err
	}
	if link != "" {
		return nil, fs.ErrNotExist
	}
	return c.root.Lstat(filepath.FromSlash(full))
}

func gitMetadata(name string) bool {
	return slices.Contains(strings.Split(name, "/"), ".git")
}

// current is the listing to serve, or why there is none.
func (c *visibleCheckout) current() (*visibleTree, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.listing, c.err
}

// Err is why the filesystem stopped serving, nil while it does.
func (v *VisibleFilesystem) Err() error {
	_, err := v.checkout.current()
	return err
}

// Close stops watching and releases the checkout, for every view of it.
func (v *VisibleFilesystem) Close() error {
	checkout := v.checkout
	var stopped error
	if checkout.follower != nil {
		stopped = checkout.follower.stop()
	}
	checkout.mu.Lock()
	defer checkout.mu.Unlock()
	checkout.err = fs.ErrClosed
	return errors.Join(stopped, checkout.root.Close())
}

// Open implements fs.FS.
func (v *VisibleFilesystem) Open(name string) (fs.File, error) {
	full, node, err := v.resolve("open", name)
	if err != nil {
		return nil, err
	}
	if node.IsDir() {
		entries, err := v.ReadDir(name)
		if err != nil {
			return nil, err
		}
		return &visibleDirectory{info: node, entries: entries}, nil
	}
	file, err := v.checkout.openFile(full)
	if err != nil {
		return nil, pathError("open", name, err)
	}
	return file, nil
}

// ReadFile implements fs.ReadFileFS.
func (v *VisibleFilesystem) ReadFile(name string) (_ []byte, resultErr error) {
	full, node, err := v.resolve("read", name)
	if err != nil {
		return nil, err
	}
	if node.IsDir() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: errors.New("is a directory")}
	}
	file, err := v.checkout.openFile(full)
	if err != nil {
		return nil, pathError("read", name, err)
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	return io.ReadAll(file)
}

// Stat implements fs.StatFS, from the disk rather than the listing.
func (v *VisibleFilesystem) Stat(name string) (fs.FileInfo, error) {
	_, node, err := v.resolve("stat", name)
	return node, err
}

// ReadDir implements fs.ReadDirFS.
func (v *VisibleFilesystem) ReadDir(name string) ([]fs.DirEntry, error) {
	full, node, err := v.resolve("readdir", name)
	if err != nil {
		return nil, err
	}
	if !node.IsDir() {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	v.checkout.mu.RLock()
	defer v.checkout.mu.RUnlock()
	listing := v.checkout.listing
	entries := []fs.DirEntry{}
	for _, child := range listing.children[full] {
		if node := listing.nodes[child]; v.shows(child, node) {
			entries = append(entries, fs.FileInfoToDirEntry(node.info))
		}
	}
	for _, child := range v.revealed.childrenOf(full) {
		if _, listed := listing.nodes[child]; listed {
			continue
		}
		if node := v.revealed.nodes[child]; v.shows(child, node) {
			entries = append(entries, fs.FileInfoToDirEntry(node.info))
		}
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// shows decides one path by its own rules, whatever its parents are.
func (v *VisibleFilesystem) shows(full string, node visibleNode) bool {
	if visible, _, matched := v.rules.match(full, node.info.IsDir()); matched {
		return visible
	}
	return !node.ignored
}

// resolve finds what the view shows at name: its path in the checkout and its
// state on disk now.
func (v *VisibleFilesystem) resolve(op, name string) (string, fs.FileInfo, error) {
	if !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
		return "", nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	full := path.Join(v.base, name)
	visible, err := v.visible(full)
	if err == nil && !visible {
		err = fs.ErrNotExist
	}
	if err != nil {
		return "", nil, &fs.PathError{Op: op, Path: name, Err: err}
	}
	info, err := v.checkout.lstat(full)
	if err != nil {
		return "", nil, pathError(op, name, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return "", nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return full, info, nil
}

// visible reports whether full and every folder between it and the view's base
// are shown.
func (v *VisibleFilesystem) visible(full string) (bool, error) {
	v.checkout.mu.RLock()
	defer v.checkout.mu.RUnlock()
	if v.checkout.err != nil {
		return false, v.checkout.err
	}
	return v.visibleLocked(full), nil
}

func (v *VisibleFilesystem) visibleLocked(full string) bool {
	for ; full != v.base; full = path.Dir(full) {
		node, listed := v.checkout.listing.nodes[full]
		if !listed {
			node, listed = v.revealed.node(full)
		}
		if !listed || !v.shows(full, node) {
			return false
		}
	}
	return true
}

// openFile opens a regular file, not one a symlink has replaced since it was
// listed.
func (c *visibleCheckout) openFile(full string) (*os.File, error) {
	listed, err := c.lstat(full)
	if err != nil {
		return nil, err
	}
	if !listed.Mode().IsRegular() {
		return nil, fs.ErrNotExist
	}
	return c.root.Open(filepath.FromSlash(full))
}

// pathError names the path as the caller did, not as the checkout does.
func pathError(op, name string, err error) error {
	var inner *fs.PathError
	if errors.As(err, &inner) {
		err = inner.Err
	}
	return &fs.PathError{Op: op, Path: name, Err: err}
}

type visibleDirectory struct {
	info    fs.FileInfo
	entries []fs.DirEntry
	offset  int
}

func (d *visibleDirectory) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *visibleDirectory) Close() error               { return nil }
func (d *visibleDirectory) Read([]byte) (int, error)   { return 0, errors.New("is a directory") }

func (d *visibleDirectory) ReadDir(count int) ([]fs.DirEntry, error) {
	rest := d.entries[d.offset:]
	if count > 0 {
		if len(rest) == 0 {
			return nil, io.EOF
		}
		rest = rest[:min(count, len(rest))]
	}
	d.offset += len(rest)
	return slices.Clone(rest), nil
}
