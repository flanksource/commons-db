package context

import (
	"time"

	"github.com/flanksource/commons-db/types"
)

// exchangeOIDCToken has no workload to be the identity of.
func exchangeOIDCToken(_ Context, _ string, _ types.OIDCSource) (string, time.Time, error) {
	return "", time.Time{}, ErrWebAssembly
}
