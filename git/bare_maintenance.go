package git

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var objectIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// BareRef is a ref's full name and direct object ID, including for annotated tags.
type BareRef struct{ Name, SHA string }

// BareRefsOptions selects namespaces and optionally sorts by committer date, then name.
type BareRefsOptions struct {
	Prefixes    []string
	OldestFirst bool
}

// Refs lists raw refs in b. An empty Prefixes list selects every ref.
func (b *Bare) Refs(ctx context.Context, options BareRefsOptions) ([]BareRef, error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname)", "--sort=refname"}
	if options.OldestFirst {
		args = append(args, "--sort=committerdate")
	}
	for _, prefix := range options.Prefixes {
		if err := validateFullRef(prefix); err != nil {
			return nil, err
		}
	}
	out, err := b.runMaintenance(ctx, append(args, options.Prefixes...), nil)
	if err != nil {
		return nil, err
	}
	var refs []BareRef
	for _, line := range lines(out) {
		name, sha, ok := strings.Cut(line, " ")
		if !ok || !objectIDPattern.MatchString(sha) {
			return nil, fmt.Errorf("unexpected ref %q in %s", line, b.Dir)
		}
		refs = append(refs, BareRef{Name: name, SHA: sha})
	}
	return refs, nil
}

// DeleteRefs atomically removes refs whose current object IDs all match.
func (b *Bare) DeleteRefs(ctx context.Context, refs []BareRef) error {
	if len(refs) == 0 {
		return nil
	}
	var deletes strings.Builder
	for _, ref := range refs {
		if err := validateFullRef(ref.Name); err != nil {
			return err
		}
		if !objectIDPattern.MatchString(ref.SHA) {
			return fmt.Errorf("delete %s: invalid object ID %q", ref.Name, ref.SHA)
		}
		fmt.Fprintf(&deletes, "delete %s %s\n", ref.Name, ref.SHA)
	}
	_, err := b.runMaintenance(ctx, []string{"update-ref", "--no-deref", "--stdin"}, []byte(deletes.String()))
	return err
}

// ObjectBytes measures the local object store, including loose objects, packs and garbage.
func (b *Bare) ObjectBytes(ctx context.Context) (int64, error) {
	counts, err := b.countObjects(ctx)
	if err != nil {
		return 0, err
	}
	var bytes int64
	for _, field := range []string{"size", "size-pack", "size-garbage"} {
		kibibytes := counts[field]
		if kibibytes > (math.MaxInt64-bytes)/1024 {
			return 0, fmt.Errorf("object usage in %s exceeds int64 bytes", b.Dir)
		}
		bytes += kibibytes * 1024
	}
	return bytes, nil
}

// ReachableObjectBytes measures each on-disk object reachable from the given object IDs once.
func (b *Bare) ReachableObjectBytes(ctx context.Context, tips []string) (int64, error) {
	if len(tips) == 0 {
		return 0, nil
	}
	for _, tip := range tips {
		if !objectIDPattern.MatchString(tip) {
			return 0, fmt.Errorf("measure reachable objects: invalid object ID %q", tip)
		}
	}
	if err := requireGitFeature(ctx, gitRevListDiskUsage); err != nil {
		return 0, err
	}
	out, err := b.runMaintenance(ctx, []string{"rev-list", "--objects", "--disk-usage", "--use-bitmap-index", "--stdin"}, []byte(strings.Join(tips, "\n")+"\n"))
	if err != nil {
		return 0, err
	}
	bytes, err := strconv.ParseInt(out, 10, 64)
	if err != nil || bytes < 0 {
		return 0, fmt.Errorf("invalid reachable object size %q in %s", out, b.Dir)
	}
	return bytes, nil
}

// GCOptions uses Git's configured prune grace when PruneBefore is zero.
type GCOptions struct{ PruneBefore time.Time }

// GC compacts a bare repository in the foreground. The caller coordinates concurrent writes.
func (b *Bare) GC(ctx context.Context, options GCOptions) error {
	args := []string{"gc", "--quiet"}
	if !options.PruneBefore.IsZero() {
		args = append(args, "--prune="+options.PruneBefore.Format(time.RFC3339))
	}
	_, err := b.runMaintenance(ctx, args, nil)
	return err
}

func (b *Bare) countObjects(ctx context.Context) (map[string]int64, error) {
	out, err := b.runMaintenance(ctx, []string{"count-objects", "-v"}, nil)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int64)
	for _, line := range lines(out) {
		name, value, _ := strings.Cut(line, ": ")
		if name == "alternate" || name == "warning" {
			continue
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil || count < 0 {
			return nil, fmt.Errorf("unexpected count-objects line %q in %s", line, b.Dir)
		}
		counts[name] = count
	}
	for _, field := range []string{"size", "size-pack"} {
		if _, ok := counts[field]; !ok {
			return nil, fmt.Errorf("git count-objects did not report %s in %s", field, b.Dir)
		}
	}
	return counts, nil
}

func (b *Bare) runMaintenance(ctx context.Context, args []string, stdin []byte) (string, error) {
	if b.Dir == "" {
		return "", fmt.Errorf("bare repository directory is required")
	}
	out, err := run(ctx, command{dir: b.Dir, args: append([]string{"--no-replace-objects", "--git-dir=."}, args...), stdin: stdin})
	if err != nil {
		return "", fmt.Errorf("bare repository %s: %w", b.Dir, err)
	}
	return out, nil
}
