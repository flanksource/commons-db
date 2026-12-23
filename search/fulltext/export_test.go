package fulltext

import (
	"context"
	"time"
)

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
