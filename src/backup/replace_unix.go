//go:build !windows

package backup

import "os"

func replaceBackupFile(source, destination string) error {
	return os.Rename(source, destination)
}
