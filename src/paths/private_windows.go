//go:build windows

package paths

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// SecurePrivatePath applies the startup mode's private ACL policy.
func SecurePrivatePath(path string, directory, systemMode bool, serviceName string) error {
	if directory {
		return securePrivateDirectory(path, systemMode, serviceName)
	}
	return securePrivateFile(path, systemMode, serviceName)
}

func openPrivateFile(path string, systemMode bool) (*os.File, error) {
	if !systemMode {
		return os.Open(path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("open private file handle")
	}
	return file, nil
}

func securePrivateFileHandle(file *os.File, systemMode bool, serviceName string) error {
	if !systemMode {
		return nil
	}
	acl, err := privatePathACL(false, serviceName)
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(
		windows.Handle(file.Fd()),
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
}

func openPrivateDirectory(path string, systemMode bool) (*os.File, error) {
	if !systemMode {
		return os.Open(path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("open private directory handle")
	}
	return file, nil
}

func securePrivateDirectoryHandle(file *os.File, systemMode bool, serviceName string) error {
	if !systemMode {
		return nil
	}
	acl, err := privatePathACL(true, serviceName)
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(
		windows.Handle(file.Fd()),
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
}

func privatePathACL(directory bool, serviceName string) (*windows.ACL, error) {
	inheritance := uint32(windows.NO_INHERITANCE)
	if directory {
		inheritance = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	accounts := []struct {
		name string
		kind windows.TRUSTEE_TYPE
	}{
		{name: "NT SERVICE\\" + serviceName, kind: windows.TRUSTEE_IS_GROUP},
		{name: "NT AUTHORITY\\SYSTEM", kind: windows.TRUSTEE_IS_USER},
		{name: "BUILTIN\\Administrators", kind: windows.TRUSTEE_IS_GROUP},
	}
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(accounts))
	for _, account := range accounts {
		sid, _, _, err := windows.LookupSID("", account.name)
		if err != nil {
			return nil, err
		}
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  account.kind,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return nil, err
	}
	return acl, nil
}
