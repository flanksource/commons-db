//go:build !wasm

package context

import "github.com/flanksource/commons-db/artifact"

// Blobs returns the artifact store attached with WithBlobs (or
// artifact.WithStore), or artifact.ErrNoStore.
func (k Context) Blobs() (*artifact.Store, error) {
	return artifact.Blobs(k)
}

func (k Context) WithBlobs(store *artifact.Store) Context {
	return k.WithValue(artifact.StoreKey{}, store)
}
