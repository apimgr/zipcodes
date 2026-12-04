//go:build !windows

package app

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

func dropServicePrivileges() error {
	account, err := user.Lookup("zipcodes")
	if err != nil {
		return fmt.Errorf("look up zipcodes service account: %w", err)
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return fmt.Errorf("parse service UID: %w", err)
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return fmt.Errorf("parse service GID: %w", err)
	}
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return fmt.Errorf("set service supplementary groups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("set service GID: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("set service UID: %w", err)
	}
	if os.Geteuid() == 0 || os.Getuid() == 0 {
		return fmt.Errorf("privilege drop did not take effect")
	}
	return nil
}
