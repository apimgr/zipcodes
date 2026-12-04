//go:build windows

package update

import "os"

func stagingFileModeIsPrivate(os.FileInfo) bool      { return true }
func stagingDirectoryModeIsPrivate(os.FileInfo) bool { return true }
