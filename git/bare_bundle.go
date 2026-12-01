// Git bundles of a Bare: a ref written out with its history, and a bundle of one branch read back in.
package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"
)

// bundleRefPrefix is where FetchBundle puts the branch a bundle holds.
const bundleRefPrefix = "refs/commons-bundle/"

// WriteBundle writes ref and its history to w as a git bundle, as git writes it, without holding
// the bundle in memory.
func (b *Bare) WriteBundle(ctx context.Context, ref string, w io.Writer) error {
	if err := ValidateRevision(ref); err != nil {
		return err
	}
	if _, err := run(ctx, command{dir: b.Dir, env: baseEnv(foregroundMaintenance...), stdout: w,
		args: []string{"bundle", "create", "-", ref}}); err != nil {
		return fmt.Errorf("bundle %s of %s: %w", ref, b.Dir, err)
	}
	return nil
}

// FetchBundle reads the one ref bundle holds, a branch or HEAD, into b under a ref of its own,
// FullName of the head it returns, whose Name is the branch's (or HEAD). drop deletes that ref; the
// commits stay. A bundle of any other number of refs is refused.
func (b *Bare) FetchBundle(ctx context.Context, bundle io.Reader) (head Ref, drop func() error, err error) {
	file, err := os.CreateTemp("", "commons-bundle-*.bundle")
	if err != nil {
		return Ref{}, nil, fmt.Errorf("save the bundle: %w", err)
	}
	defer func() { err = errors.Join(err, os.Remove(file.Name())) }()
	if _, err := io.Copy(file, bundle); err != nil {
		return Ref{}, nil, errors.Join(fmt.Errorf("save the bundle: %w", err), file.Close())
	}
	if err := file.Close(); err != nil {
		return Ref{}, nil, fmt.Errorf("save the bundle: %w", err)
	}
	heads, err := b.git(ctx, "bundle", "list-heads", file.Name())
	if err != nil {
		return Ref{}, nil, fmt.Errorf("read the bundle: %w", err)
	}
	branches := lines(heads)
	if len(branches) != 1 {
		return Ref{}, nil, fmt.Errorf("the bundle has %d branches; it must have one", len(branches))
	}
	sha, name, _ := strings.Cut(branches[0], " ")
	kind := RefHead
	if strings.HasPrefix(name, "refs/heads/") {
		kind = RefBranch
	}
	incoming := bundleRefPrefix + uuid.NewString()
	if _, err := b.git(ctx, "fetch", "--quiet", "--no-tags", "--end-of-options", file.Name(), name+":"+incoming); err != nil {
		return Ref{}, nil, fmt.Errorf("read %s from the bundle into %s: %w", name, b.Dir, err)
	}
	drop = func() error { return b.DeleteRef(context.WithoutCancel(ctx), incoming) }
	return Ref{Name: strings.TrimPrefix(name, "refs/heads/"), FullName: incoming, SHA: sha, Kind: kind}, drop, nil
}
