package dbtest

import (
	"path/filepath"

	"github.com/flanksource/commons-db/localowner"
)

const linuxSharedMemory = "/dev/shm"

// ramBackedDataDir returns a directory on /dev/shm after checking that it is a
// tmpfs at least size bytes large. /dev/shm always exists, so no lock is needed.
func ramBackedDataDir(name string, size uint64, _ string) (string, error) {
	stat, err := localowner.InspectMount(linuxSharedMemory)
	if err != nil {
		return "", err
	}
	if err := validateTmpfs(linuxSharedMemory, filesystemStat{
		Tmpfs:         stat.Tmpfs,
		CapacityBytes: stat.Capacity,
	}, size); err != nil {
		return "", err
	}
	return filepath.Join(linuxSharedMemory, name), nil
}
