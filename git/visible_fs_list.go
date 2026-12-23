package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// visibleNode is a listed file or folder; ignored is whether the native rules
// hide it.
type visibleNode struct {
	info    fs.FileInfo
	ignored bool
}

// visibleTree is a listing by slash-separated path from the checkout's root.
type visibleTree struct {
	nodes    map[string]visibleNode
	children map[string][]string
	// repositories are the checkout, ".", and the nested ones, each with the
	// environment its git commands run in.
	repositories map[string][]string
	// files are WorktreeScope.Files, for a listing that is followed.
	files map[string]fs.FileInfo
}

func newVisibleTree() *visibleTree {
	return &visibleTree{nodes: map[string]visibleNode{}, children: map[string][]string{}, repositories: map[string][]string{}, files: map[string]fs.FileInfo{}}
}

func (t *visibleTree) node(name string) (visibleNode, bool) {
	if t == nil {
		return visibleNode{}, false
	}
	node, listed := t.nodes[name]
	return node, listed
}

func (t *visibleTree) childrenOf(name string) []string {
	if t == nil {
		return nil
	}
	return t.children[name]
}

func (t *visibleTree) add(name string, node visibleNode) {
	if _, listed := t.nodes[name]; !listed {
		parent := path.Dir(name)
		t.children[parent] = append(t.children[parent], name)
	}
	t.nodes[name] = node
}

// repositoryOf is the innermost listed repository holding name.
func (t *visibleTree) repositoryOf(name string) string {
	for {
		if _, nested := t.repositories[name]; nested || name == "." {
			return name
		}
		name = path.Dir(name)
	}
}

// visibleLister lists a checkout again and again. The ignore settings of each
// repository, which cost two or three git calls to read, are kept until forget.
type visibleLister struct {
	directory string
	// followed also finds the files the settings come from.
	followed bool
	settings map[string]ignoreSettings
}

// ignoreSettings are what a repository's git commands run under and the user's
// files behind it.
type ignoreSettings struct {
	env []string
	// configs are the global configuration files as they were before they were
	// read, by path.
	configs map[string]fs.FileInfo
	// excludes is the user's own ignore file, empty when there can be none.
	excludes string
}

func (l *visibleLister) forget() { clear(l.settings) }

func listCheckout(ctx context.Context, directory string) (*visibleTree, error) {
	return (&visibleLister{directory: directory, settings: map[string]ignoreSettings{}}).list(ctx)
}

func (l *visibleLister) list(ctx context.Context) (*visibleTree, error) {
	tree := newVisibleTree()
	pending := []string{"."}
	for len(pending) > 0 {
		nested, err := l.listRepository(ctx, tree, pending[0])
		if err != nil {
			if _, gone := os.Lstat(filepath.Join(l.directory, filepath.FromSlash(pending[0]), ".git")); pending[0] == "." || !missing(gone) {
				return nil, err
			}
			// The nested repository was removed while it was being listed.
			nested = nil
		}
		pending = append(pending[1:], nested...)
	}
	tree.pruneEmptyFolders()
	return tree, nil
}

// listRepository adds one repository's visible paths to tree and returns the
// repositories nested in it.
func (l *visibleLister) listRepository(ctx context.Context, tree *visibleTree, repository string) ([]string, error) {
	canonical := filepath.Join(l.directory, filepath.FromSlash(repository))
	settings, known := l.settings[repository]
	if !known {
		root, err := repositoryRoot(ctx, canonical)
		if errors.Is(err, ErrNotRepository) || (err == nil && root != canonical) {
			// A .git that names no repository: Git lists nothing in the folder.
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if settings, err = l.readSettings(ctx, canonical); err != nil {
			return nil, err
		}
		l.settings[repository] = settings
	}
	if err := settings.stamp(tree.files); err != nil {
		return nil, err
	}
	visible, err := listVisible(ctx, canonical, settings.env)
	if err != nil {
		return nil, err
	}
	tree.repositories[repository] = settings.env
	var nested []string
	// Sorted, a folder comes before what it holds.
	for _, absolute := range sortedKeys(visible.paths) {
		name := filepath.ToSlash(strings.TrimPrefix(absolute[len(l.directory):], string(filepath.Separator)))
		folder, err := tree.addFromDisk(absolute, name)
		if err != nil {
			return nil, err
		}
		if !folder {
			continue
		}
		if _, err := os.Lstat(filepath.Join(absolute, ".git")); err == nil {
			nested = append(nested, name)
		} else if !missing(err) {
			return nil, err
		}
	}
	return nested, nil
}

func (l *visibleLister) readSettings(ctx context.Context, directory string) (ignoreSettings, error) {
	settings := ignoreSettings{configs: map[string]fs.FileInfo{}}
	if l.followed {
		for _, path := range globalConfigFiles() {
			if err := stampFile(settings.configs, path); err != nil {
				return settings, err
			}
		}
	}
	var err error
	if settings.env, err = visibilityEnvironment(ctx, directory); err == nil && l.followed {
		settings.excludes, err = excludesFile(ctx, directory, settings.env)
	}
	return settings, err
}

// stamp adds the state of the settings' files to files.
func (s ignoreSettings) stamp(files map[string]fs.FileInfo) error {
	maps.Copy(files, s.configs)
	if s.excludes == "" {
		return nil
	}
	return stampFile(files, s.excludes)
}

func stampFile(files map[string]fs.FileInfo, path string) error {
	info, err := os.Stat(path)
	if err != nil && !missing(err) {
		return fmt.Errorf("inspect Git settings %q: %w", path, err)
	}
	files[path] = info
	return nil
}

// globalConfigFiles are where Git reads the user's settings from, existing or
// not. A file one of them includes is not among them.
func globalConfigFiles() []string {
	if path, set := os.LookupEnv("GIT_CONFIG_GLOBAL"); set {
		if path == "" {
			return nil
		}
		return []string{path}
	}
	var files []string
	if folder := userGitFolder(); folder != "" {
		files = append(files, filepath.Join(folder, "config"))
	}
	if home := os.Getenv("HOME"); home != "" {
		files = append(files, filepath.Join(home, ".gitconfig"))
	}
	return files
}

// userGitFolder is Git's folder in the user's configuration, empty when the
// environment names no place for it, where Git looks for nothing.
func userGitFolder() string {
	if config := os.Getenv("XDG_CONFIG_HOME"); config != "" {
		return filepath.Join(config, "git")
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".config", "git")
	}
	return ""
}

// excludesFile is the core.excludesFile in force under env, or Git's default.
func excludesFile(ctx context.Context, directory string, env []string) (string, error) {
	configured, err := run(ctx, command{dir: directory, env: env, args: []string{"config", "--path", "--get", "core.excludesFile"}})
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		if folder := userGitFolder(); folder != "" {
			return filepath.Join(folder, "ignore"), nil
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read excludesFile: %w", err)
	}
	if configured != "" && !filepath.IsAbs(configured) {
		configured = filepath.Join(directory, configured)
	}
	return configured, nil
}

// addFromDisk adds the path Git listed, unless it is gone from disk, is not a
// file or folder, lies beyond a symlink or has a name fs.FS cannot spell. It
// reports whether it added a folder.
func (t *visibleTree) addFromDisk(absolute, name string) (bool, error) {
	if !fs.ValidPath(name) {
		return false, nil
	}
	if parent := path.Dir(name); parent != "." {
		if node, listed := t.nodes[parent]; !listed || !node.info.IsDir() {
			return false, nil
		}
	}
	info, err := os.Lstat(absolute)
	if missing(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect Git-visible path %q: %w", absolute, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return false, nil
	}
	t.add(name, visibleNode{info: info})
	return info.IsDir(), nil
}

// missing reports whether err means the path, or a folder leading to it, is
// not there.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// pruneEmptyFolders drops the folders whose tracked files are all gone from
// disk, deepest first.
func (t *visibleTree) pruneEmptyFolders() {
	for _, name := range slices.Backward(sortedKeys(t.nodes)) {
		if !t.nodes[name].info.IsDir() || len(t.children[name]) > 0 {
			continue
		}
		delete(t.nodes, name)
		parent := path.Dir(name)
		t.children[parent] = slices.DeleteFunc(t.children[parent], func(child string) bool { return child == name })
	}
}

// reveal reads what the view's `!pattern` overrides may show of the ignored
// files: nil when it has none. Git names an ignored folder without listing it,
// so such a folder is read from disk, and only if the view shows it or lies
// within it.
func (v *VisibleFilesystem) reveal(ctx context.Context, listing *visibleTree) (*visibleTree, error) {
	if !v.rules.reveals {
		return nil, nil
	}
	revealed := newVisibleTree()
	for _, repository := range sortedKeys(listing.repositories) {
		if !nestedPaths(repository, v.base) {
			continue
		}
		canonical := filepath.Join(v.checkout.directory, filepath.FromSlash(repository))
		listed, err := run(ctx, command{dir: canonical, env: listing.repositories[repository],
			args: []string{"--no-optional-locks", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory", "--", "."}})
		if err != nil {
			return nil, fmt.Errorf("list ignored paths under %q: %w", canonical, err)
		}
		ignored := strings.Split(strings.TrimSuffix(listed, "\x00"), "\x00")
		for index, item := range ignored {
			// A folder that is not itself ignored is named too, before the
			// ignored files that are all it holds.
			if strings.HasSuffix(item, "/") && index+1 < len(ignored) && strings.HasPrefix(ignored[index+1], item) {
				continue
			}
			if name := path.Join(repository, item); item != "" && fs.ValidPath(name) {
				if err := v.revealPath(revealed, listing, name); err != nil {
					return nil, err
				}
			}
		}
	}
	return revealed, nil
}

// nestedPaths reports whether one path is the other or lies within it.
func nestedPaths(a, b string) bool {
	return a == "." || b == "." || a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// revealPath adds what the view shows of the ignored file or folder at name.
func (v *VisibleFilesystem) revealPath(revealed, listing *visibleTree, name string) error {
	if !nestedPaths(name, v.base) {
		return nil
	}
	if v.base != "." && strings.HasPrefix(v.base, name+"/") {
		name = v.base
	}
	absolute := filepath.Join(v.checkout.directory, filepath.FromSlash(name))
	info, err := os.Lstat(absolute)
	if missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if name != v.base {
		node := visibleNode{info: info, ignored: true}
		if (!info.IsDir() && !info.Mode().IsRegular()) || !v.shows(name, node) {
			return nil
		}
		if err := v.revealParents(revealed, listing, name); err != nil {
			return err
		}
		revealed.add(name, node)
	}
	if !info.IsDir() {
		return nil
	}
	children, err := os.ReadDir(absolute)
	if err != nil && !missing(err) {
		return err
	}
	for _, child := range children {
		if child.Name() == ".git" || !fs.ValidPath(child.Name()) {
			continue
		}
		if err := v.revealPath(revealed, listing, path.Join(name, child.Name())); err != nil {
			return err
		}
	}
	return nil
}

// revealParents adds the folders leading to name that Git did not list because
// they hold only ignored files. They are not ignored themselves.
func (v *VisibleFilesystem) revealParents(revealed, listing *visibleTree, name string) error {
	for parent := path.Dir(name); parent != "." && parent != v.base; parent = path.Dir(parent) {
		if _, listed := listing.nodes[parent]; listed {
			return nil
		}
		if _, added := revealed.nodes[parent]; added {
			return nil
		}
		info, err := os.Lstat(filepath.Join(v.checkout.directory, filepath.FromSlash(parent)))
		if err != nil {
			return err
		}
		revealed.add(parent, visibleNode{info: info})
	}
	return nil
}
