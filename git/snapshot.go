package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const snapshotRefs = "refs/*/snapshots/*/*"

var snapshotNamespace = regexp.MustCompile("^[a-z][a-z0-9-]*$")

// SnapshotOptions pins Base or a private commit with Files overlaid on Base.
// Folder replaces the whole tree with the folder's non-ignored contents.
type SnapshotOptions struct {
	Repository              *Repository
	Namespace, Base, Folder string
	Files                   []FileChange
	Time                    time.Time
	// Retain records ownership under the same lock used for pruning.
	Retain func(context.Context, string) error
}

// Snapshot stores a local-only commit without checking out or publishing a branch.
func (c *Cache) Snapshot(ctx context.Context, o SnapshotOptions) (sha string, err error) {
	if !snapshotNamespace.MatchString(o.Namespace) || !fullSHAPattern.MatchString(o.Base) || (o.Folder != "" && len(o.Files) > 0) {
		return "", fmt.Errorf("%w: invalid snapshot namespace, base or content", ErrInvalidSource)
	}
	m, err := c.mirrorPaths(o.Repository)
	if err != nil {
		return "", err
	}
	ctx, release, err := m.lockWrite(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, release()) }()
	if err = m.ensure(ctx, o.Repository); err != nil {
		return "", err
	}
	if !hasCommit(ctx, m.git, o.Base) {
		if _, err = fetchRefs(ctx, m, o.Repository, []Ref{{Name: o.Base, SHA: o.Base, Kind: RefSHA}}); err != nil {
			return "", err
		}
	}
	sha = o.Base
	if o.Folder != "" || len(o.Files) > 0 {
		sha, err = m.snapshotCommit(ctx, o)
		if err != nil {
			return "", err
		}
	}
	if err = m.retain(ctx, []string{sha}, false); err != nil {
		return "", err
	}
	if err = m.pinSnapshot(ctx, o, sha); err != nil {
		return "", err
	}
	if o.Retain != nil {
		err = o.Retain(ctx, sha)
	}
	return sha, err
}

type SnapshotRetention struct {
	Repository *Repository
	Namespace  string
	Time       time.Time
	Unused     func(context.Context, string) (bool, error)
}

// PruneSnapshots only removes older months' refs explicitly released by their owner.
func (c *Cache) PruneSnapshots(ctx context.Context, o SnapshotRetention) (err error) {
	if !snapshotNamespace.MatchString(o.Namespace) || o.Unused == nil {
		return fmt.Errorf("%w: snapshot namespace and ownership check required", ErrInvalidSource)
	}
	m, err := c.mirrorPaths(o.Repository)
	if err != nil {
		return err
	}
	ctx, release, err := m.lockWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	prefix := "refs/" + o.Namespace + "/snapshots/"
	refs, err := run(ctx, command{dir: m.git, args: []string{"for-each-ref", "--format=%(refname) %(objectname)", prefix}})
	if err != nil {
		return err
	}
	if o.Time.IsZero() {
		o.Time = time.Now()
	}
	var updates strings.Builder
	for _, line := range lines(refs) {
		ref, sha, _ := strings.Cut(line, " ")
		month, id, _ := strings.Cut(strings.TrimPrefix(ref, prefix), "/")
		when, err := time.Parse("200601", month)
		if err != nil || id != sha || !fullSHAPattern.MatchString(sha) {
			return fmt.Errorf("invalid snapshot ref %q", line)
		}
		if when.Format("200601") >= o.Time.UTC().Format("200601") {
			continue
		}
		unused, err := o.Unused(ctx, sha)
		if err != nil {
			return err
		}
		if unused {
			fmt.Fprintf(&updates, "delete %s %s\n", ref, sha)
		}
	}
	if updates.Len() > 0 {
		_, err = run(ctx, command{dir: m.git, args: []string{"update-ref", "--stdin"}, stdin: []byte(updates.String())})
	}
	return err
}

func (m mirrorPaths) pinSnapshot(ctx context.Context, o SnapshotOptions, sha string) error {
	prefix := "refs/" + o.Namespace + "/snapshots/"
	refs, err := run(ctx, command{dir: m.git, args: []string{"for-each-ref", "--format=%(objectname)", prefix + "*/" + sha}})
	if err != nil {
		return err
	}
	if refs == sha {
		return nil
	}
	if refs != "" {
		return fmt.Errorf("conflicting snapshot refs for %s: %s", sha, refs)
	}
	if o.Time.IsZero() {
		o.Time = time.Now()
	}
	ref := prefix + o.Time.UTC().Format("200601") + "/" + sha
	_, err = run(ctx, command{dir: m.git, args: []string{"update-ref", ref, sha, strings.Repeat("0", len(sha))}})
	return err
}

func (m mirrorPaths) snapshotCommit(ctx context.Context, o SnapshotOptions) (sha string, err error) {
	mirror, err := filepath.Abs(m.git)
	if err != nil {
		return "", fmt.Errorf("resolve snapshot mirror: %w", err)
	}
	scratch, err := os.MkdirTemp(filepath.Dir(mirror), "snapshot-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	index := indexScratch{mirror: mirror, index: filepath.Join(scratch, "index")}
	if o.Folder != "" {
		index.trustFileMode = true
		index.tree, err = filepath.Abs(o.Folder)
		if err != nil {
			return "", err
		}
		err = index.snapshotFolder(ctx)
	} else {
		index.tree = filepath.Join(scratch, "tree")
		if err := os.Mkdir(index.tree, 0o755); err != nil {
			return "", fmt.Errorf("create scratch work tree: %w", err)
		}
		if _, err = index.run(ctx, nil, "read-tree", o.Base); err == nil {
			err = index.stage(ctx, o.Files)
		}
	}
	if err != nil {
		return "", err
	}
	tree, err := index.run(ctx, nil, "write-tree")
	if err != nil {
		return "", err
	}
	base, err := run(ctx, command{dir: mirror, args: []string{"rev-parse", o.Base + "^{tree}"}})
	if err != nil {
		return "", err
	}
	if tree == base {
		return o.Base, nil
	}
	// A fixed identity and date give the same tree and parent the same SHA.
	env := append(baseEnv(), "GIT_AUTHOR_NAME=Snapshot", "GIT_AUTHOR_EMAIL=snapshot@example.invalid", "GIT_COMMITTER_NAME=Snapshot", "GIT_COMMITTER_EMAIL=snapshot@example.invalid", "GIT_AUTHOR_DATE=@0 +0000", "GIT_COMMITTER_DATE=@0 +0000")
	return run(ctx, command{dir: mirror, env: env, args: []string{"commit-tree", tree, "-p", o.Base, "-m", o.Namespace + " snapshot"}})
}

func (s indexScratch) snapshotFolder(ctx context.Context) error {
	if _, err := s.run(ctx, nil, "read-tree", "--empty"); err != nil {
		return err
	}
	for dir := s.tree; ; dir = filepath.Dir(dir) {
		_, err := os.Stat(filepath.Join(dir, ".git"))
		if err == nil {
			names, err := runBytes(ctx, command{dir: s.tree, args: []string{"ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", "."}})
			if err != nil {
				return err
			}
			names, err = snapshotFolderEntries(s.tree, names)
			if err != nil {
				return err
			}
			_, err = s.run(ctx, names, "update-index", "--add", "--remove", "-z", "--stdin")
			return err
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	_, err := s.run(ctx, nil, "add", "-A", "--", ".")
	return err
}

func snapshotFolderEntries(folder string, names []byte) ([]byte, error) {
	entries := make([]byte, 0, len(names))
	for name := range bytes.SplitSeq(bytes.TrimSuffix(names, []byte{0}), []byte{0}) {
		if len(name) == 0 {
			continue
		}
		path := filepath.Join(folder, string(name))
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			// Git stages nested repositories as gitlinks. Ordinary directories
			// are represented by their children in the path list.
			if _, err := os.Stat(filepath.Join(path, ".git")); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
		}
		entries = append(entries, name...)
		entries = append(entries, 0)
	}
	return entries, nil
}
