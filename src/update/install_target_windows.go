//go:build windows

package update

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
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
	processOwner, err := windowsProcessOwner()
	if err != nil {
		return installTarget{}, err
	}
	if startedElevated {
		if !windows.GetCurrentProcessToken().IsElevated() || !isProtectedWindowsOwner(directoryOwner) || !isProtectedWindowsOwner(fileOwner) {
			return installTarget{}, fmt.Errorf("system update requires an elevated administrator and administrator-owned executable path")
		}
		if err := protectedDirectoryACL(directory, directoryOwner); err != nil {
			return installTarget{}, err
		}
		if err := probeDirectoryWrite(directory); err != nil {
			return installTarget{}, fmt.Errorf("administrator cannot write executable directory: %w", err)
		}
		return installTarget{kind: systemInstall, owner: fileOwner, mode: info.Mode().Perm(), dir: directory}, nil
	}
	if fileOwner != processOwner || directoryOwner != processOwner {
		return installTarget{}, fmt.Errorf("user update requires the current user to own the executable and its directory")
	}
	if err := probeDirectoryWrite(directory); err != nil {
		return installTarget{}, fmt.Errorf("user cannot write executable directory: %w", err)
	}
	return installTarget{kind: userInstall, owner: processOwner, mode: info.Mode().Perm(), dir: directory, configDir: configDir}, nil
}

func windowsOwner(path string) (string, error) {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", fmt.Errorf("read filesystem owner: %w", err)
	}
	if descriptor == nil || !descriptor.IsValid() {
		return "", fmt.Errorf("filesystem owner is unavailable")
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return "", fmt.Errorf("read filesystem owner: %w", err)
	}
	return owner.String(), nil
}

func ownerOfPath(path string) (string, error) { return windowsOwner(path) }

func windowsProcessOwner() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read process owner: %w", err)
	}
	return user.User.Sid.String(), nil
}

func isWindowsAdminOwner(owner string) bool {
	return owner == "S-1-5-32-544" || owner == "S-1-5-18"
}

func isProtectedWindowsOwner(owner string) bool {
	return isWindowsAdminOwner(owner) || strings.HasPrefix(owner, "S-1-5-80-")
}

func protectedDirectoryACL(directory, owner string) error {
	descriptor, err := windows.GetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("inspect executable directory access: %w", err)
	}
	if descriptor == nil || !descriptor.IsValid() {
		return fmt.Errorf("executable directory access rules are unavailable")
	}
	acl, present, err := descriptor.DACL()
	if err != nil {
		return fmt.Errorf("inspect executable directory access: %w", err)
	}
	if !present || acl == nil {
		return fmt.Errorf("executable directory has an unrestricted access list")
	}
	const writeAccessMask = 0x00000002 | 0x00000004 | 0x00000010 | 0x00000100 | 0x00010000 | 0x00040000 | 0x00080000 | 0x10000000 | 0x40000000
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &ace); err != nil {
			return fmt.Errorf("read executable directory access rule: %w", err)
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Mask&writeAccessMask == 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("executable directory contains an unrecognized write access rule")
		}
		principal := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		principalName := principal.String()
		if principalName == owner || principalName == "S-1-3-0" || isProtectedWindowsOwner(principalName) {
			continue
		}
		return fmt.Errorf("executable directory grants write access to a non-administrator")
	}
	return nil
}

func probeDirectoryWrite(directory string) error {
	file, err := os.CreateTemp(directory, ".zipcodes-update-check-*")
	if err != nil {
		return err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return os.Remove(path)
}

func secureRollbackDirectory(path string, target installTarget) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect rollback directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("rollback path must be a real directory")
	}
	owner, err := windowsOwner(path)
	if err != nil {
		return err
	}
	if target.kind == userInstall && owner != target.owner {
		return fmt.Errorf("rollback directory has an unexpected owner")
	}
	if target.kind == systemInstall {
		if !isProtectedWindowsOwner(owner) {
			return fmt.Errorf("system rollback directory has an unexpected owner")
		}
		return nil
	}
	if target.kind == userInstall {
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("secure rollback directory: %w", err)
		}
		if err := secureUserRollbackACL(path); err != nil {
			return err
		}
	}
	return nil
}

func secureUserRollbackACL(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("read rollback directory owner: %w", err)
	}
	entry := windows.EXPLICIT_ACCESS{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.SET_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, nil)
	if err != nil {
		return fmt.Errorf("create private rollback directory access list: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("secure rollback directory access list: %w", err)
	}
	return nil
}

func verifyOwnedPrivateFile(path, owner string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("file must be regular and non-symlink")
	}
	actual, err := windowsOwner(path)
	if err != nil {
		return err
	}
	if actual != owner && !(isProtectedWindowsOwner(owner) && isProtectedWindowsOwner(actual)) {
		return fmt.Errorf("file has an unexpected owner")
	}
	return nil
}

func syncDirectory(string) error { return nil }
