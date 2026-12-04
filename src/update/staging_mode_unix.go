//go:build !windows

package update

import "os"

func stagingFileModeIsPrivate(info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0
}

func stagingDirectoryModeIsPrivate(info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0
}
