//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
)

func preserveFileOwner(path string, source os.FileInfo) error {
	sourceStat, ok := source.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("configuration owner metadata is unavailable")
	}
	target, err := os.Stat(path)
	if err != nil {
		return err
	}
	targetStat, ok := target.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("temporary configuration owner metadata is unavailable")
	}
	if sourceStat.Uid == targetStat.Uid && sourceStat.Gid == targetStat.Gid {
		return nil
	}
	return os.Chown(path, int(sourceStat.Uid), int(sourceStat.Gid))
}

func fileOwner(info os.FileInfo) (uint32, uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return stat.Uid, stat.Gid, true
}
