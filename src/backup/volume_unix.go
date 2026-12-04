//go:build darwin || freebsd || linux

package backup

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func filesystemCapacity(path string) (int64, int64, error) {
	var stats unix.Statfs_t
	if err := unix.Statfs(path, &stats); err != nil {
		return 0, 0, fmt.Errorf("inspect backup filesystem: %w", err)
	}
	free := uint64(stats.Bavail) * uint64(stats.Bsize)
	total := uint64(stats.Blocks) * uint64(stats.Bsize)
	if free > uint64(^uint64(0)>>1) || total > uint64(^uint64(0)>>1) {
		return 0, 0, fmt.Errorf("filesystem capacity exceeds supported range")
	}
	return int64(free), int64(total), nil
}
