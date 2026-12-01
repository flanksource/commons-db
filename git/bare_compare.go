// Comparing two commits in a Bare: the files and lines a range changed, how far apart the commits
// are, and a range's footprint.
package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ChangedFile is a file a range changed and its added and deleted lines. A binary file's lines aren't
// counted (Binary).
type ChangedFile struct {
	Change
	Adds, Dels int
	Binary     bool
}

// RangeStat is a range's footprint: the commits in it, and the files and lines its endpoints'
// trees differ by. A binary file counts as a file and adds no lines.
type RangeStat struct {
	Commits, Files, Adds, Dels int
}

// ChangedFiles are the files that differ between base and head, a rename once under its new path,
// with their added and deleted lines.
func (b *Bare) ChangedFiles(ctx context.Context, base, head string) ([]ChangedFile, error) {
	if err := validateRevisions(base, head); err != nil {
		return nil, err
	}
	raw, err := runBytes(ctx, command{dir: b.Dir, args: diffTreeArgs([]string{base, head}, ChangesOptions{Renames: true})})
	if err != nil {
		return nil, fmt.Errorf("list the files %s..%s of %s changed: %w", base, head, b.Dir, err)
	}
	changes, err := parseChanges(string(raw))
	if err != nil {
		return nil, err
	}
	counts, err := b.numstat(ctx, base, head)
	if err != nil {
		return nil, err
	}
	files := make([]ChangedFile, len(changes))
	for index, change := range changes {
		counted := counts[change.Path]
		files[index] = ChangedFile{Change: change, Adds: counted.adds, Dels: counted.dels, Binary: counted.binary}
	}
	return files, nil
}

// Compare counts the commits only in head (Ahead) and only in base (Behind), and finds where their
// histories meet.
func (b *Bare) Compare(ctx context.Context, base, head string) (Comparison, error) {
	if err := validateRevisions(base, head); err != nil {
		return Comparison{}, err
	}
	var comparison Comparison
	counts, err := run(ctx, command{dir: b.Dir, args: []string{"rev-list", "--left-right", "--count", "--end-of-options", base + "..." + head}})
	if err != nil {
		return Comparison{}, fmt.Errorf("count the commits between %s and %s in %s: %w", base, head, b.Dir, err)
	}
	if _, err := fmt.Sscanf(counts, "%d\t%d", &comparison.Behind, &comparison.Ahead); err != nil {
		return Comparison{}, fmt.Errorf("parse rev-list counts %q: %w", counts, err)
	}
	if comparison.MergeBase, err = b.MergeBase(ctx, base, head); err != nil {
		return Comparison{}, err
	}
	return comparison, nil
}

// RangeStat is the footprint of from..to: the commits in to and not in from, and the files and
// lines the two trees differ by.
func (b *Bare) RangeStat(ctx context.Context, from, to string) (RangeStat, error) {
	if err := validateRevisions(from, to); err != nil {
		return RangeStat{}, err
	}
	count, err := run(ctx, command{dir: b.Dir, args: []string{"rev-list", "--count", "--end-of-options", from + ".." + to}})
	if err != nil {
		return RangeStat{}, fmt.Errorf("count the commits %s..%s of %s: %w", from, to, b.Dir, err)
	}
	stat := RangeStat{}
	if stat.Commits, err = strconv.Atoi(count); err != nil {
		return RangeStat{}, fmt.Errorf("parse rev-list count %q: %w", count, err)
	}
	counts, err := b.numstat(ctx, from, to)
	if err != nil {
		return RangeStat{}, err
	}
	for _, counted := range counts {
		stat.Files++
		stat.Adds += counted.adds
		stat.Dels += counted.dels
	}
	return stat, nil
}

type lineCount struct {
	adds, dels int
	binary     bool
}

// numstat is the added and deleted lines of each file base and head differ by, by its path in head.
func (b *Bare) numstat(ctx context.Context, base, head string) (map[string]lineCount, error) {
	out, err := runBytes(ctx, command{dir: b.Dir, args: []string{"diff", "--numstat", "-z", "-M", "--no-ext-diff", "--end-of-options", base, head, "--"}})
	if err != nil {
		return nil, fmt.Errorf("count the lines %s..%s of %s changed: %w", base, head, b.Dir, err)
	}
	counts := map[string]lineCount{}
	rest := string(out)
	for rest != "" {
		var record string
		record, rest, _ = strings.Cut(rest, "\x00")
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid numstat record %q", record)
		}
		path := fields[2]
		if path == "" {
			// A rename: its old path, then its new one, follow.
			_, rest, _ = strings.Cut(rest, "\x00")
			path, rest, _ = strings.Cut(rest, "\x00")
		}
		if fields[0] == "-" && fields[1] == "-" {
			counts[path] = lineCount{binary: true}
			continue
		}
		adds, addsErr := strconv.Atoi(fields[0])
		dels, delsErr := strconv.Atoi(fields[1])
		if addsErr != nil || delsErr != nil {
			return nil, fmt.Errorf("invalid numstat record %q", record)
		}
		counts[path] = lineCount{adds: adds, dels: dels}
	}
	return counts, nil
}
