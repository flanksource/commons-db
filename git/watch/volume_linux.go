package watch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// LocalVolume reports whether path is on a volume whose changes inotify sees
// whoever makes them, which excludes network shares and folders a virtual
// machine shares with its host.
func LocalVolume(path string) (bool, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return false, fmt.Errorf("stat the volume of %s: %w", path, err)
	}
	switch uint32(stat.Type) {
	case unix.NFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC,
		unix.AFS_SUPER_MAGIC, unix.CEPH_SUPER_MAGIC, unix.V9FS_MAGIC, unix.FUSE_SUPER_MAGIC:
		return false, nil
	}
	return true, nil
}
