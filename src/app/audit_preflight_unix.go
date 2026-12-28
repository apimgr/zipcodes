//go:build !windows

package app

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func verifyAuditAppendTarget(path string) error {
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_APPEND|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open existing audit log safely: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("open existing audit log safely: invalid file descriptor")
	}
	info, err := file.Stat()
	closeErr := file.Close()
	if err != nil {
		return fmt.Errorf("inspect existing audit log: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close existing audit log after preflight: %w", closeErr)
	}
	if !info.Mode().IsRegular() {
		return errors.New("existing audit log is not a regular file")
	}
	return nil
}
