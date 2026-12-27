package profiles

import (
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/mem"
)

// availableMemory is what this process can still take: the least of what the
// machine has free, what its container has left, and what GOMEMLIMIT has left.
func availableMemory() uint64 {
	available := uint64(math.MaxUint64)
	if machine, err := mem.VirtualMemory(); err == nil {
		available = machine.Available
	}
	if container, limited := containerMemory("/sys/fs/cgroup"); limited {
		available = min(available, container)
	}
	if limit := debug.SetMemoryLimit(-1); limit != math.MaxInt64 {
		sample := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		metrics.Read(sample)
		available = min(available, remaining(uint64(limit), sample[0].Value.Uint64()-sample[1].Value.Uint64()))
	}
	if available == math.MaxUint64 {
		return 0
	}
	return available
}

// containerMemory reads a cgroup v2 directory. The page cache the kernel would
// give back is not counted as used.
func containerMemory(directory string) (uint64, bool) {
	limit, err := readCount(filepath.Join(directory, "memory.max"))
	if err != nil {
		return 0, false
	}
	used, err := readCount(filepath.Join(directory, "memory.current"))
	if err != nil {
		return 0, false
	}
	stat, _ := os.ReadFile(filepath.Join(directory, "memory.stat"))
	for line := range strings.Lines(string(stat)) {
		if value, found := strings.CutPrefix(line, "inactive_file "); found {
			cache, _ := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			used = remaining(used, cache)
		}
	}
	return remaining(limit, used), true
}

func readCount(path string) (uint64, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(content)), 10, 64)
}

func remaining(limit, used uint64) uint64 {
	if used >= limit {
		return 0
	}
	return limit - used
}
