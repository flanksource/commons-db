package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrMergeConflict means two versions of a file changed the same lines, or
// are not text and so cannot be merged.
var ErrMergeConflict = errors.New("the versions conflict")

// FileVersions are three versions of one file: Ours and Theirs each edited Base.
type FileVersions struct{ Base, Ours, Theirs []byte }

// maxMergeConflicts is the largest conflict count git merge-file exits with;
// it reports errors as 255.
const maxMergeConflicts = 127

// MergeFile combines both edits with git merge-file, touching no repository.
func MergeFile(ctx context.Context, versions FileVersions) (merged []byte, err error) {
	dir, err := os.MkdirTemp("", "git-merge-file-")
	if err != nil {
		return nil, fmt.Errorf("merge file: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	args := []string{"merge-file", "--stdout", "--quiet"}
	for _, version := range []struct {
		name    string
		content []byte
	}{{"ours", versions.Ours}, {"base", versions.Base}, {"theirs", versions.Theirs}} {
		if bytes.IndexByte(version.content, 0) >= 0 {
			return nil, fmt.Errorf("%w: binary content", ErrMergeConflict)
		}
		path := filepath.Join(dir, version.name)
		if err := os.WriteFile(path, version.content, 0o600); err != nil {
			return nil, fmt.Errorf("merge file: %w", err)
		}
		args = append(args, path)
	}
	merged, err = runBytes(ctx, command{dir: dir, args: args})
	if code := exitCode(err); code > 0 && code <= maxMergeConflicts {
		return nil, ErrMergeConflict
	}
	return merged, err
}
