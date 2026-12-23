package watch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// LocalVolume reports whether path is on a volume of this machine. FSEvents
// does not report what another machine changes on a network share.
func LocalVolume(path string) (bool, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return false, fmt.Errorf("stat the volume of %s: %w", path, err)
	}
	return stat.Flags&unix.MNT_LOCAL != 0, nil
}
