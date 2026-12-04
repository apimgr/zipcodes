//go:build windows

package backup

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func filesystemCapacity(path string) (int64, int64, error) {
	volumePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, fmt.Errorf("encode backup filesystem path: %w", err)
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(volumePath, &available, &total, &free); err != nil {
		return 0, 0, fmt.Errorf("inspect backup filesystem: %w", err)
	}
	if available > uint64(^uint64(0)>>1) || total > uint64(^uint64(0)>>1) {
		return 0, 0, fmt.Errorf("filesystem capacity exceeds supported range")
	}
	return int64(available), int64(total), nil
}
