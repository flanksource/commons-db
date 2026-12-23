package fulltext

import "time"

// SetSaveDelay changes how long after a change an index is saved, until the returned func is called.
func SetSaveDelay(delay time.Duration) (restore func()) {
	held := saveDelay
	saveDelay = delay
	return func() { saveDelay = held }
}
