package app

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

var startupChown = os.Chown

type startupOwnershipError struct {
	path  string
	cause error
}

func (err startupOwnershipError) Error() string {
	return fmt.Sprintf("set owner on %s: %v", err.path, err.cause)
}
func (err startupOwnershipError) Unwrap() error { return err.cause }

type startupRepairPath struct {
	path         string
	backupOnly   bool
	rootModeOnly bool
	private      bool
}

func repairStartupPaths(paths []startupRepairPath, uid, gid int, systemMode bool) error {
	seen := make(map[string]struct{}, len(paths))
	backupRoots := make([]string, 0)
	for _, managed := range paths {
		if !managed.backupOnly || managed.path == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(managed.path)
		if err == nil {
			if absolute, absErr := filepath.Abs(resolved); absErr == nil {
				backupRoots = append(backupRoots, filepath.Clean(absolute))
			}
		}
	}
	for _, managed := range paths {
		if managed.path == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(managed.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("resolve managed path %s: %w", managed.path, err)
		}
		resolved, err = filepath.Abs(resolved)
		if err != nil {
			return fmt.Errorf("resolve managed path %s: %w", managed.path, err)
		}
		if _, ok := seen[resolved]; ok {
			continue
		}
		seen[resolved] = struct{}{}
		info, err := os.Lstat(resolved)
		if err != nil {
			return fmt.Errorf("inspect managed path %s: %w", managed.path, err)
		}
		if managed.backupOnly {
			if !info.IsDir() {
				return fmt.Errorf("backup path %s is not a directory", managed.path)
			}
			if err := repairStartupEntry(resolved, info, uid, gid, systemMode, true, managed.private); err != nil {
				var ownershipErr startupOwnershipError
				if errors.As(err, &ownershipErr) {
					log.Printf("WARN could not repair backup directory ownership %s: %v", managed.path, ownershipErr.cause)
					continue
				}
				return fmt.Errorf("repair backup directory %s: %w", managed.path, err)
			}
			continue
		}
		if !info.IsDir() {
			return fmt.Errorf("managed path %s is not a directory", managed.path)
		}
		if err := filepath.WalkDir(resolved, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			for _, backupRoot := range backupRoots {
				if pathWithin(path, backupRoot) {
					if entry.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			return repairStartupEntry(path, info, uid, gid, systemMode, !managed.rootModeOnly || path == resolved, managed.private)
		}); err != nil {
			return fmt.Errorf("repair managed path %s: %w", managed.path, err)
		}
	}
	return nil
}

func repairStartupEntry(path string, info os.FileInfo, uid, gid int, systemMode, repairMode, private bool) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	var ownershipErr error
	if owner, group, ok := startupOwner(info); ok && (owner != uid || group != gid) {
		if err := startupChown(path, uid, gid); err != nil {
			ownershipErr = startupOwnershipError{path: path, cause: err}
		} else {
			log.Printf("INFO repaired startup path ownership %s: %d:%d -> %d:%d", path, owner, group, uid, gid)
		}
	}
	if !repairMode {
		return ownershipErr
	}
	var mode os.FileMode
	switch {
	case info.IsDir():
		mode = 0o700
		if systemMode {
			mode = 0o755
		}
	case info.Mode().IsRegular():
		mode = 0o600
		if systemMode {
			mode = 0o644
		}
	default:
		return nil
	}
	if private || isPrivateStartupPath(path) {
		if info.IsDir() {
			mode = 0o700
		} else {
			mode = 0o600
		}
	}
	if info.Mode().Perm() == mode {
		return ownershipErr
	}
	oldMode := info.Mode().Perm()
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	log.Printf("INFO repaired startup path mode %s: %04o -> %04o", path, oldMode, mode)
	return ownershipErr
}

func pathWithin(path, parent string) bool {
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	parent, err = filepath.Abs(filepath.Clean(parent))
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(parent, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func isPrivateStartupPath(path string) bool {
	clean := filepath.Clean(path)
	base := filepath.Base(clean)
	if base == "server.yml" || base == "secrets.yml" {
		return true
	}
	for _, component := range []string{"server.d", "assets", "ssl", "tor", "i2p", "security"} {
		if clean == component || strings.HasSuffix(clean, string(filepath.Separator)+component) || strings.Contains(clean, string(filepath.Separator)+component+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
