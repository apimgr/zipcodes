package backup

import (
	"errors"
	"math"
)

const DefaultDiskThresholdPercent int64 = 90

// VolumeStats reports free and used capacity visible to the process.
type VolumeStats struct {
	FreeBytes   int64
	TotalBytes  int64
	UsedPercent int64
}

// ReadVolumeStats measures a filesystem without applying a backup policy.
func ReadVolumeStats(path string) (VolumeStats, error) {
	freeBytes, totalBytes, err := filesystemCapacity(path)
	if err != nil {
		return VolumeStats{}, err
	}
	if totalBytes <= 0 || freeBytes < 0 || freeBytes > totalBytes {
		return VolumeStats{}, errors.New("filesystem returned invalid capacity values")
	}
	used := math.Ceil((1 - float64(freeBytes)/float64(totalBytes)) * 100)
	if used < 0 {
		used = 0
	}
	if used > 100 {
		used = 100
	}
	return VolumeStats{FreeBytes: freeBytes, TotalBytes: totalBytes, UsedPercent: int64(used)}, nil
}

// CheckVolumeCapacity measures a filesystem and applies the backup free-space guard.
func CheckVolumeCapacity(path string, previousBackupSize, thresholdPercent int64) (VolumeStats, error) {
	stats, err := ReadVolumeStats(path)
	if err != nil {
		return VolumeStats{}, err
	}
	if err := CheckDiskCapacity(stats.FreeBytes, stats.UsedPercent, thresholdPercent, previousBackupSize); err != nil {
		return stats, err
	}
	return stats, nil
}
