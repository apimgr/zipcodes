//go:build !windows

package update

import (
	"fmt"
	"os"
	"syscall"
)

func replaceBinary(current, staged string) error {
	info, err := os.Stat(current)
	if err != nil {
		return err
	}
	if err := os.Chmod(staged, info.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(staged, current); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	return nil
}

func RestartSelf() error {
	return restartSelfWithArgs(os.Args[1:])
}

func RestartSelfWithUpdateAttempt(version string) error {
	if !validUpdateVersion(version) {
		return fmt.Errorf("invalid update attempt version %q", version)
	}
	return restartSelfWithEnvironment(os.Args[1:], restartEnvironment(version, false))
}

func RestartSelfWithoutUpdateAttempt() error {
	return restartSelfWithEnvironment(os.Args[1:], restartEnvironment("", true))
}

func restartSelfWithArgs(args []string) error {
	return restartSelfWithEnvironment(args, os.Environ())
}

func restartSelfWithEnvironment(args, environment []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, append([]string{exe}, args...), environment)
}

func CleanupOldBinary() error { return nil }
