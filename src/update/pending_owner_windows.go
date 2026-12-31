//go:build windows

package update

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func classifyPendingInstallTarget(path, configDir string, startedElevated bool) (installTarget, error) {
	if !windowsServicePendingReader(startedElevated) {
		return classifyInstallTarget(path, configDir, startedElevated)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return installTarget{}, fmt.Errorf("inspect executable path: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return installTarget{}, fmt.Errorf("executable must be a regular non-symlink file")
	}
	directory := filepath.Dir(path)
	dirInfo, err := os.Lstat(directory)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		if err != nil {
			return installTarget{}, fmt.Errorf("inspect executable directory: %w", err)
		}
		return installTarget{}, fmt.Errorf("executable directory must be a real directory")
	}
	fileOwner, err := windowsOwner(path)
	if err != nil {
		return installTarget{}, err
	}
	directoryOwner, err := windowsOwner(directory)
	if err != nil {
		return installTarget{}, err
	}
	if !windowsServicePendingReadAllowed(true, false, fileOwner, directoryOwner) {
		return installTarget{}, fmt.Errorf("Windows service pending-update reads require a protected install owner")
	}
	if err := protectedDirectoryACL(directory, directoryOwner); err != nil {
		return installTarget{}, err
	}
	return installTarget{kind: systemInstall, owner: fileOwner, mode: info.Mode().Perm(), dir: directory}, nil
}

func windowsServicePendingReader(startedElevated bool) bool {
	return os.Getenv(windowsServiceEnvironment) == "1" && !startedElevated
}

func pendingServiceReadOnly(startedElevated bool) bool {
	return windowsServicePendingReader(startedElevated)
}

func windowsServicePendingReadAllowed(serverProcess, startedElevated bool, fileOwner, directoryOwner string) bool {
	return serverProcess && !startedElevated && isProtectedWindowsOwner(fileOwner) && isProtectedWindowsOwner(directoryOwner)
}

func setFileOwnerToDirectoryOwner(path, directory string) error {
	descriptor, err := windows.GetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if descriptor == nil || !descriptor.IsValid() {
		return fmt.Errorf("directory ownership is unavailable")
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
}

func setFileOwner(path, owner string) error {
	sid, err := windows.StringToSid(owner)
	if err != nil {
		return fmt.Errorf("parse Windows file owner: %w", err)
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, sid, nil, nil, nil)
}
