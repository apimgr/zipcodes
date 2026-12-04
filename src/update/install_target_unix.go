//go:build !windows

package update

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

type installKind uint8

const (
	systemInstall installKind = iota + 1
	userInstall
)

type installTarget struct {
	kind      installKind
	owner     string
	mode      os.FileMode
	dir       string
	configDir string
}

func classifyInstallTarget(path, configDir string, startedElevated bool) (installTarget, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return installTarget{}, fmt.Errorf("inspect executable path: %w", err)
	}
	if !info.Mode().IsRegular() {
		return installTarget{}, fmt.Errorf("executable must be a regular non-symlink file")
	}
	directory := filepath.Dir(path)
	dirInfo, err := os.Lstat(directory)
	if err != nil {
		return installTarget{}, fmt.Errorf("inspect executable directory: %w", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return installTarget{}, fmt.Errorf("executable directory must be a real directory")
	}
	fileOwner, err := ownerOfPath(path)
	if err != nil {
		return installTarget{}, err
	}
	dirOwner, err := ownerOfPath(directory)
	if err != nil {
		return installTarget{}, err
	}
	if startedElevated {
		if os.Geteuid() != 0 || fileOwner != "0" || dirOwner != "0" || dirInfo.Mode().Perm()&0o022 != 0 || dirInfo.Mode().Perm()&0o200 == 0 {
			return installTarget{}, fmt.Errorf("system update requires a root-owned executable in a root-owned, administrator-writable directory")
		}
		return installTarget{kind: systemInstall, owner: "0", mode: info.Mode().Perm(), dir: directory}, nil
	}
	euid := strconv.Itoa(os.Geteuid())
	if fileOwner != euid || dirOwner != euid || dirInfo.Mode().Perm()&0o200 == 0 {
		return installTarget{}, fmt.Errorf("user update requires the current user to own the executable and its writable directory")
	}
	return installTarget{kind: userInstall, owner: euid, mode: info.Mode().Perm(), dir: directory, configDir: configDir}, nil
}

func ownerOfPath(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("cannot inspect filesystem owner")
	}
	return strconv.FormatUint(uint64(stat.Uid), 10), nil
}

func secureRollbackDirectory(path string, target installTarget) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect rollback directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("rollback path must be a real directory")
	}
	owner, err := ownerOfPath(path)
	if err != nil {
		return err
	}
	if owner != target.owner {
		return fmt.Errorf("rollback directory has an unexpected owner")
	}
	if target.kind == systemInstall {
		if info.Mode().Perm()&0o022 != 0 || info.Mode().Perm()&0o200 == 0 {
			return fmt.Errorf("system rollback directory is writable by non-administrators or not writable by its owner")
		}
		return nil
	}
	if target.kind == systemInstall {
		if info.Mode().Perm()&0o022 != 0 || info.Mode().Perm()&0o200 == 0 {
			return fmt.Errorf("system rollback directory is writable by non-administrators or not writable by its owner")
		}
		return nil
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("secure rollback directory: %w", err)
	}
	return nil
}

func verifyOwnedPrivateFile(path, owner string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("file must be regular and owner-only")
	}
	actual, err := ownerOfPath(path)
	if err != nil {
		return err
	}
	if actual != owner {
		return fmt.Errorf("file has an unexpected owner")
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}
