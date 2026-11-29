package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Fingerprint struct {
	Root string
	SHA  string
}

// WorktreeFingerprint hashes HEAD, refs and Git's changed paths with their modification times,
// sizes and modes. It stats dirty files without reading their contents; ignored files are
// excluded, under the ignore rules ListVisiblePaths applies.
func WorktreeFingerprint(ctx context.Context, directory string) (Fingerprint, error) {
	root, err := repositoryRoot(ctx, directory)
	if err != nil {
		return Fingerprint{}, err
	}
	env, err := visibilityEnvironment(ctx, root)
	if err != nil {
		return Fingerprint{}, err
	}
	status, err := readStatus(ctx, root, env)
	if err != nil {
		return Fingerprint{}, err
	}
	return fingerprintStatus(ctx, status)
}

// worktreeStatus is one porcelain v2 status of a repository's whole worktree.
type worktreeStatus struct {
	root    string
	env     []string
	output  []byte
	head    string
	records []statusRecord
}

// statusRecord is one changed path; original is a rename's or copy's source path.
type statusRecord struct{ path, original string }

func readStatus(ctx context.Context, root string, env []string) (worktreeStatus, error) {
	output, err := runBytes(ctx, command{dir: root, env: env, args: []string{"--no-optional-locks", "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all", "--ignore-submodules=none", "-z"}})
	if err != nil {
		return worktreeStatus{}, err
	}
	status := worktreeStatus{root: root, env: env, output: output}
	status.head, status.records, err = parseStatus(output)
	return status, err
}

// fingerprintStatus hashes a status with the repository's refs and the metadata of every
// changed path.
func fingerprintStatus(ctx context.Context, status worktreeStatus) (Fingerprint, error) {
	refs, err := run(ctx, command{dir: status.root, args: []string{"for-each-ref", "--format=%(objectname) %(refname)"}})
	if err != nil {
		return Fingerprint{}, err
	}
	parts := []string{"worktree-fingerprint-v1", status.root, string(status.output), refs}
	for _, record := range status.records {
		metadata, err := fingerprintFile(ctx, filepath.Join(status.root, record.path))
		if err != nil {
			return Fingerprint{}, err
		}
		parts = append(parts, record.path, metadata)
	}
	var encoded strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&encoded, "%d:%s", len(part), part)
	}
	digest := sha256.Sum256([]byte(encoded.String()))
	return Fingerprint{Root: status.root, SHA: hex.EncodeToString(digest[:])}, nil
}

// parseStatus reads HEAD from the branch.oid header, empty before the first commit, and every
// changed path of a porcelain v2 -z status.
func parseStatus(status []byte) (string, []statusRecord, error) {
	var head string
	var records []statusRecord
	entries := strings.Split(string(status), "\x00")
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if oid, found := strings.CutPrefix(entry, "# branch.oid "); found {
			if oid != "(initial)" {
				head = oid
			}
			continue
		}
		if entry == "" || strings.HasPrefix(entry, "# ") {
			continue
		}
		fields := 0
		original := ""
		switch entry[0] {
		case '1':
			fields = 9
		case '2':
			fields = 10
			i++
			if i >= len(entries) || entries[i] == "" {
				return "", nil, fmt.Errorf("git rename record has no original path")
			}
			original = entries[i]
		case 'u':
			fields = 11
		case '?':
			fields = 2
		default:
			return "", nil, fmt.Errorf("unexpected Git status record %q", entry)
		}
		parts := strings.SplitN(entry, " ", fields)
		if len(parts) != fields || !filepath.IsLocal(parts[fields-1]) {
			return "", nil, fmt.Errorf("invalid Git status record %q", entry)
		}
		records = append(records, statusRecord{path: parts[fields-1], original: original})
	}
	return head, records, nil
}

func fingerprintFile(ctx context.Context, path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "deleted", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat dirty path %s: %w", path, err)
	}
	metadata := fmt.Sprintf("%d:%d:%d", info.ModTime().UnixNano(), info.Size(), info.Mode())
	if info.IsDir() {
		nested, err := WorktreeFingerprint(ctx, path)
		if err != nil {
			return "", err
		}
		metadata += ":" + nested.SHA
	} else if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		metadata += ":" + target
	}
	return metadata, nil
}
