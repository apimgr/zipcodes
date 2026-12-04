package database

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func validateDatabaseFilesystem(path string) error {
	if strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
		return fmt.Errorf("SQLite database path %q is a network share; local storage is required", path)
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("cannot verify local SQLite storage for %q: %w", path, err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	bestMount, bestType := "", ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		separator := -1
		for index, field := range fields {
			if field == "-" {
				separator = index
				break
			}
		}
		if separator < 0 || separator+1 >= len(fields) || len(fields) < 5 {
			continue
		}
		mountpoint := unescapeMountField(fields[4])
		if (absolute == mountpoint || strings.HasPrefix(absolute, strings.TrimSuffix(mountpoint, "/")+"/")) && len(mountpoint) >= len(bestMount) {
			bestMount, bestType = mountpoint, fields[separator+1]
		}
	}
	if remoteFilesystemType(bestType) {
		return fmt.Errorf("SQLite database path %q uses unsupported filesystem %q; local storage is required", path, bestType)
	}
	return nil
}

func remoteFilesystemType(value string) bool {
	value = strings.ToLower(value)
	for _, prefix := range []string{"nfs", "cifs", "smb", "fuse", "9p", "ceph", "sshfs", "davfs", "gluster"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func unescapeMountField(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}
