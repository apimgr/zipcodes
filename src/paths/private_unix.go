//go:build !windows

package paths

import "os"

// SecurePrivatePath applies owner-only permissions to a private file or directory.
func SecurePrivatePath(path string, directory, _ bool, _ string) error {
	mode := os.FileMode(0o600)
	if directory {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}

func openPrivateFile(path string, _ bool) (*os.File, error) {
	return os.Open(path)
}

func securePrivateFileHandle(file *os.File, _ bool, _ string) error {
	return file.Chmod(0o600)
}
