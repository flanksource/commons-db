package localowner

import (
	"fmt"
	"golang.org/x/sys/unix"
)

type Mount struct {
	Tmpfs               bool
	Capacity, Available uint64
}

func InspectMount(path string) (Mount, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return Mount{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	if stat.Bsize <= 0 {
		return Mount{}, fmt.Errorf("statfs %s: invalid block size %d", path, stat.Bsize)
	}
	block := uint64(stat.Bsize)
	return Mount{Tmpfs: stat.Type == unix.TMPFS_MAGIC, Capacity: stat.Blocks * block, Available: stat.Bavail * block}, nil
}
