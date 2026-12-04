//go:build windows

package paths

import (
	"golang.org/x/sys/windows"
)

// SecurePrivatePath applies the startup mode's private ACL policy.
func SecurePrivatePath(path string, directory, systemMode bool, serviceName string) error {
	if !systemMode {
		return nil
	}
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
			return err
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
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
}
