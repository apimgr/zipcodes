package paths

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

// SafeDirPath validates a filesystem directory and returns its absolute,
// cleaned path without treating an absolute path as a URL path.
func SafeDirPath(input string) (string, error) {
	if input == "" {
		return "", fmt.Errorf("empty path")
	}
	for _, character := range input {
		if unicode.IsControl(character) {
			return "", fmt.Errorf("path contains control characters")
		}
	}
	for _, segment := range strings.Split(filepath.ToSlash(input), "/") {
		if segment == ".." {
			return "", fmt.Errorf("path traversal")
		}
	}
	cleaned, err := filepath.Abs(filepath.Clean(input))
	if err != nil {
		return "", fmt.Errorf("resolve directory path: %w", err)
	}
	return cleaned, nil
}
