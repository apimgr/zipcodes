//go:build !windows

package app

import (
	"fmt"
	"os"
)

func prepareSystemPIDDirectory(directory string, uid, gid int) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("PID directory %s is not a real directory", directory)
	}
	if err := os.Chown(directory, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(directory, 0o755); err != nil {
		return err
	}
	return nil
}
