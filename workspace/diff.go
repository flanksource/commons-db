package workspace

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/context"
)

// Status is how a path changed between two states.
type Status string

const (
	StatusAdded       Status = "added"
	StatusModified    Status = "modified"
	StatusDeleted     Status = "deleted"
	StatusRenamed     Status = "renamed"
	StatusCopied      Status = "copied"
	StatusTypeChanged Status = "type-changed"
)

var statusCodes = map[byte]Status{
	'A': StatusAdded, 'M': StatusModified, 'D': StatusDeleted,
	'R': StatusRenamed, 'C': StatusCopied, 'T': StatusTypeChanged,
}

// Change is one changed path; From is the original path of a rename or copy.
type Change struct {
	Status Status `json:"status"`
	Path   string `json:"path"`
	From   string `json:"from,omitempty"`
	// Additions, Deletions and Binary are filled by DiffOptions.Stat; a binary
	// file has no line counts.
	Additions int  `json:"additions,omitempty"`
	Deletions int  `json:"deletions,omitempty"`
	Binary    bool `json:"binary,omitempty"`
}

// DiffOptions selects the two states to compare. Each is a revision — a
// snapshot commit, refs/snapshots/<name>, or any commit-ish — and empty means
// the workspace's current working state.
type DiffOptions struct {
	From, To string
	// Patch also renders a binary-safe unified diff.
	Patch bool
	// Stat also counts each change's added and deleted lines.
	Stat bool
	// Paths limits the diff to these paths, matched literally, never as globs;
	// empty compares everything. A rename pairs only when both its paths are named.
	Paths []string
}

type DiffResult struct {
	Changes []Change `json:"changes"`
	Patch   string   `json:"patch,omitempty"`
}

// Diff compares two states of the workspace.
func (w *Workspace) Diff(ctx context.Context, opts DiffOptions) (*DiffResult, error) {
	from, err := w.resolveTree(ctx, opts.From)
	if err != nil {
		return nil, err
	}
	to, err := w.resolveTree(ctx, opts.To)
	if err != nil {
		return nil, err
	}
	changes, err := diffTrees(ctx, w.Dir, from, to, opts.Paths...)
	if err != nil {
		return nil, err
	}
	if opts.Stat {
		if err := countLines(ctx, w.Dir, from, to, opts.Paths, changes); err != nil {
			return nil, err
		}
	}
	result := &DiffResult{Changes: changes}
	if opts.Patch {
		patch, err := gitOutput(ctx, w.Dir, diffTreeArgs([]string{"-p", "--binary", "-M"}, from, to, opts.Paths)...)
		if err != nil {
			return nil, err
		}
		result.Patch = string(patch)
	}
	return result, nil
}

func (w *Workspace) resolveTree(ctx context.Context, rev string) (string, error) {
	if rev == "" {
		return w.workingTree(ctx)
	}
	return gitString(ctx, w.Dir, "rev-parse", "--verify", "--end-of-options", rev+"^{tree}")
}

// Outgoing is the net change between two commits; an empty from means the
// empty tree, so every path in to is reported as added.
func (w *Workspace) Outgoing(ctx context.Context, from, to string) ([]Change, error) {
	if from == "" {
		var err error
		if from, err = emptyTree(ctx, w.Dir); err != nil {
			return nil, err
		}
	}
	return diffTrees(ctx, w.Dir, from, to)
}

func emptyTree(ctx context.Context, dir string) (string, error) {
	return gitCmd{Dir: dir, Stdin: []byte{}}.string(ctx, "hash-object", "-t", "tree", "--stdin")
}

func diffTrees(ctx context.Context, dir, from, to string, paths ...string) ([]Change, error) {
	out, err := gitOutput(ctx, dir, diffTreeArgs([]string{"-r", "-z", "--name-status", "-M"}, from, to, paths)...)
	if err != nil {
		return nil, err
	}
	return parseNameStatus(out, from+".."+to)
}

// diffTreeArgs is a diff-tree of two trees, limited to paths taken literally.
func diffTreeArgs(options []string, from, to string, paths []string) []string {
	args := append([]string{"--literal-pathspecs", "diff-tree"}, options...)
	args = append(args, from, to)
	if len(paths) > 0 {
		args = append(append(args, "--"), paths...)
	}
	return args
}

// countLines fills the line counts of changes, the name-status of the same trees and paths.
func countLines(ctx context.Context, dir, from, to string, paths []string, changes []Change) error {
	out, err := gitOutput(ctx, dir, diffTreeArgs([]string{"-r", "-z", "--numstat", "-M"}, from, to, paths)...)
	if err != nil {
		return err
	}
	what := from + ".." + to
	byPath := make(map[string]*Change, len(changes))
	for i := range changes {
		byPath[changes[i].Path] = &changes[i]
	}
	records := splitNUL(out)
	for i := 0; i < len(records); i++ {
		fields := strings.SplitN(records[i], "\t", 3)
		if len(fields) != 3 {
			return fmt.Errorf("workspace: diff %s: invalid numstat record %q", what, records[i])
		}
		path := fields[2]
		if path == "" {
			// A rename or copy: its original path, then its new one, follow.
			if i+2 >= len(records) {
				return fmt.Errorf("workspace: diff %s: truncated numstat rename", what)
			}
			path = records[i+2]
			i += 2
		}
		change := byPath[path]
		if change == nil {
			return fmt.Errorf("workspace: diff %s: numstat names %q, which name-status does not", what, path)
		}
		if fields[0] == "-" && fields[1] == "-" {
			change.Binary = true
			continue
		}
		if change.Additions, err = strconv.Atoi(fields[0]); err == nil {
			change.Deletions, err = strconv.Atoi(fields[1])
		}
		if err != nil {
			return fmt.Errorf("workspace: diff %s: line counts of %q: %w", what, path, err)
		}
	}
	return nil
}

// parseNameStatus parses `--name-status -z` output; what names the compared
// states for errors.
func parseNameStatus(out []byte, what string) ([]Change, error) {
	records := splitNUL(out)
	var changes []Change
	for i := 0; i < len(records); i++ {
		code := records[i]
		status, ok := statusCodes[code[0]]
		if !ok {
			return nil, fmt.Errorf("workspace: diff %s: unknown status %q", what, code)
		}
		paths := 1
		if status == StatusRenamed || status == StatusCopied {
			paths = 2
		}
		if i+paths >= len(records) {
			return nil, fmt.Errorf("workspace: diff %s: truncated record after %q", what, code)
		}
		change := Change{Status: status, Path: records[i+paths]}
		if paths == 2 {
			change.From = records[i+1]
		}
		changes = append(changes, change)
		i += paths
	}
	return changes, nil
}
