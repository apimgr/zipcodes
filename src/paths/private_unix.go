//go:build !windows

package paths

import "os"

// SecurePrivatePath applies owner-only permissions to a private file or directory.
func SecurePrivatePath(path string, directory, _ bool, _ string) error {
	if directory {
		return securePrivateDirectory(path, false, "")
	}
	return securePrivateFile(path, false, "")
}

func openPrivateFile(path string, _ bool) (*os.File, error) {
	return os.Open(path)
}

func securePrivateFileHandle(file *os.File, _ bool, _ string) error {
	return file.Chmod(0o600)
}

func openPrivateDirectory(path string, _ bool) (*os.File, error) {
	return os.Open(path)
}

func securePrivateDirectoryHandle(file *os.File, _ bool, _ string) error {
	return file.Chmod(0o700)
}
