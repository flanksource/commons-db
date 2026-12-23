//go:build !darwin && !linux

package watch

// LocalVolume is false where file events are not used.
func LocalVolume(string) (bool, error) { return false, nil }
