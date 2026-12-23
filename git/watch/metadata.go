package watch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MetadataInterval is how often to stamp .git metadata.
//
// The files are stat'ed rather than their directories watched: kqueue holds a
// descriptor for every entry of a watched directory, so watching .git cost one
// for each of objects/, hooks/, logs/ and every other file there, and leaked
// the descriptors of refs directories deleted and created again. Git replaces a
// ref, HEAD or index by renaming a lock file over it, which moves the replaced
// file's identity and its directory's modification time.
const MetadataInterval = 500 * time.Millisecond

// Repository is a repository whose metadata is stamped. Root names it in errors.
type Repository struct{ Root, CommonDir string }

// Stamps are the states of files by path; a missing file's is nil.
type Stamps map[string]os.FileInfo

// StampFiles stats paths, slash separated and relative to directory.
func StampFiles(directory string, paths []string) (Stamps, error) {
	stamps := make(Stamps, len(paths))
	for _, rel := range paths {
		if err := stamps.add(rel, filepath.Join(directory, filepath.FromSlash(rel))); err != nil {
			return nil, err
		}
	}
	return stamps, nil
}

func (s Stamps) add(name, path string) error {
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	s[name] = info
	return nil
}

// MetadataPaths lists, relative to the common dir, the metadata that moves when
// refs or an index change: the common dir's HEAD, index, packed-refs and
// FETCH_HEAD, the loose refs and directories under refs/heads, the worktrees
// directory and each linked worktree's HEAD and index.
func (r Repository) MetadataPaths() ([]string, error) {
	paths := []string{"HEAD", "index", "packed-refs", "FETCH_HEAD", "worktrees"}
	heads := filepath.Join(r.CommonDir, "refs", "heads")
	err := filepath.WalkDir(heads, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".lock") {
			return nil
		}
		rel, err := filepath.Rel(r.CommonDir, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list refs of %s: %w", r.Root, err)
	}
	entries, err := os.ReadDir(filepath.Join(r.CommonDir, "worktrees"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list worktrees of %s: %w", r.Root, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			paths = append(paths, "worktrees/"+entry.Name()+"/HEAD", "worktrees/"+entry.Name()+"/index")
		}
	}
	return paths, nil
}

// StampMetadata stats each of the repository's metadata paths.
func (r Repository) StampMetadata() (Stamps, error) {
	paths, err := r.MetadataPaths()
	if err != nil {
		return nil, err
	}
	return StampFiles(r.CommonDir, paths)
}

// LinkedWorktree is the working tree the linked worktree admin dir called name
// belongs to, read from its gitdir file, which names the worktree's .git file.
func (r Repository) LinkedWorktree(name string) (string, error) {
	gitdir, err := os.ReadFile(filepath.Join(r.CommonDir, "worktrees", name, "gitdir"))
	if err != nil {
		return "", err
	}
	return filepath.Dir(strings.TrimSpace(string(gitdir))), nil
}

// Changed lists the paths whose stamp differs in after, including those only
// one of the two has.
func (s Stamps) Changed(after Stamps) []string {
	var changed []string
	for rel, info := range after {
		if !sameStamp(s[rel], info) {
			changed = append(changed, rel)
		}
	}
	for rel, info := range s {
		if _, ok := after[rel]; !ok && info != nil {
			changed = append(changed, rel)
		}
	}
	return changed
}

// sameStamp reports whether a path is unchanged between two stats. Only what a
// write moves counts: a read that updates an index's access time, or a change
// of its mode, is no change.
func sameStamp(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return before == nil && after == nil
	}
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

// OwnIndex is the path of worktree's own index: in .git when that is a
// directory, else, as for a linked worktree, in the git directory the .git file
// names. The same path can become another worktree, whose index is elsewhere,
// so the answer is not to be kept.
func OwnIndex(worktree string) (string, error) {
	dotGit := filepath.Join(worktree, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", fmt.Errorf("find the git directory of worktree %s: %w", worktree, err)
	}
	if info.IsDir() {
		return filepath.Join(dotGit, "index"), nil
	}
	content, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("%s does not name a git directory", dotGit)
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(worktree, gitDir)
	}
	return filepath.Join(gitDir, "index"), nil
}

// stampVisibility stamps the metadata of worktree that decides what Git shows
// in it: its index, the repository's info/exclude and the configuration that may
// name another ignore file. A worktree whose .git is gone has none.
func stampVisibility(worktree string) (Stamps, error) {
	index, err := OwnIndex(worktree)
	if errors.Is(err, fs.ErrNotExist) {
		return Stamps{}, nil
	}
	if err != nil {
		return nil, err
	}
	gitDir := filepath.Dir(index)
	commonDir := gitDir
	content, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if commonDir = strings.TrimSpace(string(content)); !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
	}
	stamps := Stamps{}
	for _, path := range []string{
		index, filepath.Join(commonDir, "info", "exclude"), filepath.Join(commonDir, "config"), filepath.Join(gitDir, "config.worktree"),
	} {
		if err := stamps.add(path, path); err != nil {
			return nil, err
		}
	}
	return stamps, nil
}
