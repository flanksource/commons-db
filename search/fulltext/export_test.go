package fulltext

import (
	"context"
	"errors"
	"time"
)

// LoadSaved restores the file at path as Open does once its header has passed, after which the file may be replaced.
func LoadSaved(path string) error {
	db, err := memoryDatabase()
	if err != nil {
		return err
	}
	return errors.Join(loadSaved(context.Background(), db, path), db.Close())
}

// SetSaveDelay changes how long after a change an index is saved, until the returned func is called.
func SetSaveDelay(delay time.Duration) (restore func()) {
	held := saveDelay
	saveDelay = delay
	return func() { saveDelay = held }
}

// HoldDatabase takes the index's only connection, as a long save does, until the returned func is called.
func HoldDatabase(i *Index) (release func() error, err error) {
	conn, err := i.db.Conn(context.Background())
	if err != nil {
		return nil, err
	}
	return conn.Close, nil
}
