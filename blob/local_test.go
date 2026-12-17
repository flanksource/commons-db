// Tests that a local store stays inside its root: a symlink planted under it can't redirect a
// read, write, stat or delete to a file outside.
package blob

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalKeepsThePreviousObjectWhenReplacingItFails(t *testing.T) {
	ctx := context.Background()
	const key = "run.json"
	store := Local(t.TempDir())
	require.NoError(t, store.Write(ctx, key, strings.NewReader("previous")))
	broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	require.ErrorIs(t, store.Write(ctx, key, broken), io.ErrUnexpectedEOF)
	reader, err := store.Read(ctx, key)
	require.NoError(t, err)
	defer reader.Close()
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "previous", string(data))
}

func TestPrivateLocalWritesAreReadableByTheOwnerOnly(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "blobs")
	open := Local(root)
	private := WithPrivateLocalWrites(open)
	require.NoError(t, private.Write(ctx, "logs/job.txt", strings.NewReader("private")))
	mode := func(name string) os.FileMode {
		info, err := os.Stat(filepath.Join(root, name))
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	assert.Equal(t, []os.FileMode{0o700, 0o700, 0o600}, []os.FileMode{mode("."), mode("logs"), mode("logs/job.txt")})

	shared := filepath.Join(root, "shared.txt")
	require.NoError(t, os.WriteFile(shared, []byte("shared"), 0o644))
	require.NoError(t, os.Chmod(shared, 0o644))
	require.NoError(t, open.Write(ctx, "shared.txt", strings.NewReader("still shared")))
	assert.Equal(t, os.FileMode(0o644), mode("shared.txt"), "the original store keeps its modes")
	require.NoError(t, private.Write(ctx, "shared.txt", strings.NewReader("now private")))
	assert.Equal(t, os.FileMode(0o600), mode("shared.txt"), "a private write narrows an existing file")
}

func TestPrivateLocalWritesApplyThroughAPrefix(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "blobs")
	store, err := Open(ctx, Config{Path: root, Prefix: "logs"})
	require.NoError(t, err)
	require.NoError(t, WithPrivateLocalWrites(store).Write(ctx, "job.txt", strings.NewReader("private")))
	info, err := os.Stat(filepath.Join(root, "logs", "job.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	require.NoError(t, store.Write(ctx, "shared.txt", strings.NewReader("shared")))
	info, err = os.Stat(filepath.Join(root, "logs", "shared.txt"))
	require.NoError(t, err)
	assert.NotEqual(t, os.FileMode(0o600), info.Mode().Perm(), "the original store keeps its modes")
}

func TestLocalRefusesSymlinksThatEscapeItsRoot(t *testing.T) {
	ctx := context.Background()
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.json")
	require.NoError(t, os.WriteFile(secret, []byte(`{"secret":true}`), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(root, "run-link.json")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "dir-link")))
	store := Local(root)

	_, err := store.Read(ctx, "run-link.json")
	require.Error(t, err, "read through a file symlink")
	_, err = store.Read(ctx, "dir-link/secret.json")
	require.Error(t, err, "read through a directory symlink")
	exists, err := store.Exists(ctx, "dir-link/secret.json")
	assert.False(t, exists && err == nil, "stat through a directory symlink")
	require.Error(t, store.Write(ctx, "dir-link/planted.json", strings.NewReader("x")), "write through a directory symlink")
	assert.NoFileExists(t, filepath.Join(outside, "planted.json"))
	_ = store.Delete(ctx, "dir-link/secret.json")
	assert.FileExists(t, secret, "delete through a directory symlink")
}
