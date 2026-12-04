package paths

import (
	"errors"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	ErrPathTraversal = errors.New("path traversal attempt detected")
	ErrInvalidPath   = errors.New("invalid path characters")
	ErrPathTooLong   = errors.New("path exceeds maximum length")
)

var (
	validPathSegment = regexp.MustCompile(`^[a-z0-9_-]+$`)
	validFileSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// SafePath validates and normalizes a configured identifier or URL path.
func SafePath(input string) (string, error) {
	if len(input) > 2048 {
		return "", ErrPathTooLong
	}
	if strings.Contains(input, "..") {
		return "", ErrPathTraversal
	}
	for _, segment := range strings.Split(strings.Trim(input, "/"), "/") {
		if segment == "" {
			continue
		}
		if len(segment) > 64 {
			return "", ErrPathTooLong
		}
		if !validPathSegment.MatchString(segment) {
			return "", ErrInvalidPath
		}
	}
	if input == "" {
		return "", nil
	}
	return strings.Trim(path.Clean(input), "/"), nil
}

// SafeResourcePath validates a relative file or resource path while preserving
// filename case and dots in ordinary file names.
func SafeResourcePath(input string) (string, error) {
	if len(input) > 2048 || strings.Contains(input, `\`) {
		return "", ErrPathTraversal
	}
	segments := strings.Split(strings.Trim(input, "/"), "/")
	kept := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment == "" {
			continue
		}
		if len(segment) > 255 {
			return "", ErrPathTooLong
		}
		if !validFileSegment.MatchString(segment) {
			return "", ErrInvalidPath
		}
		kept = append(kept, segment)
	}
	if len(kept) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(kept, "/"), nil
}

// SafeFilePath joins a validated resource path to a base directory and checks
// that the resulting absolute path stays within that directory.
func SafeFilePath(baseDir, userPath string) (string, error) {
	if baseDir == "" {
		return "", ErrInvalidPath
	}
	safe, err := SafeResourcePath(userPath)
	if err != nil {
		return "", err
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	absPath, err := filepath.Abs(filepath.Join(absBase, filepath.FromSlash(safe)))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(absBase, absPath)
	if err != nil {
		return "", err
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", ErrPathTraversal
	}
	return absPath, nil
}
