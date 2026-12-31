//go:build !windows

package update

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

func classifyPendingInstallTarget(path, configDir string, startedElevated bool) (installTarget, error) {
	return classifyInstallTarget(path, configDir, startedElevated)
}

func pendingServiceReadOnly(bool) bool { return false }

func setFileOwner(path, owner string) error {
	uid, err := strconv.Atoi(owner)
	if err != nil || uid < 0 {
		return fmt.Errorf("invalid Unix file owner")
	}
	if err := os.Chown(path, uid, -1); err != nil {
		return err
	}
	return nil
}

func setFileOwnerToDirectoryOwner(path, directory string) error {
	info, err := os.Stat(directory)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("directory ownership is unavailable")
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		return err
	}
	fileStat, ok := fileInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("file ownership is unavailable")
	}
	if fileStat.Uid != stat.Uid || fileStat.Gid != stat.Gid {
		if err := os.Chown(path, int(stat.Uid), int(stat.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(path, 0o600)
}
