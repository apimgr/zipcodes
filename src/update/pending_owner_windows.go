//go:build windows

package update

import (
	"fmt"

	"golang.org/x/sys/windows"
)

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
