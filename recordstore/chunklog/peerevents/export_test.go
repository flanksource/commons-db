package peerevents

import (
	"context"

	"github.com/flanksource/commons-db/lease/objectstore"
)

// Reach says why the host that announcement names cannot be reached.
func Reach(ctx context.Context, announcement objectstore.Announcement) error {
	p, err := reach(ctx, announcement)
	p.close()
	return err
}
