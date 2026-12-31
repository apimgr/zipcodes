package app

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

var startupOpen = openStartupPath
var startupChown = func(file *os.File, uid, gid int) error { return file.Chown(uid, gid) }

type startupRepairPath struct {
	path         string
	backupOnly   bool
	rootModeOnly bool
	private      bool
}

func appendResolvedPrivateTargets(managed []startupRepairPath, paths []string) ([]startupRepairPath, error) {
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect private startup path %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve private startup path %s: %w", path, err)
		}
		managed = append(managed, startupRepairPath{path: target, private: true})
	}
	return managed, nil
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
	file, err := startupOpen(path)
	if err != nil {
		return fmt.Errorf("open managed path %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	openedInfo, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect opened managed path %s: %w", path, err)
	}
	if !os.SameFile(info, openedInfo) {
		return fmt.Errorf("managed path %s changed during validation", path)
	}
	if owner, group, ok := startupOwner(openedInfo); ok && (owner != uid || group != gid) {
		if err := startupChown(file, uid, gid); err != nil {
			log.Printf("WARN could not repair startup path ownership %s: %v", path, err)
		} else {
			log.Printf("INFO repaired startup path ownership %s: %d:%d -> %d:%d", path, owner, group, uid, gid)
		}
	}
	if !repairMode {
		return nil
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
	if startupModeBits(info.Mode()) == mode {
		return nil
	}
	oldMode := startupModeBits(info.Mode())
	if err := file.Chmod(mode); err != nil {
		return err
	}
	log.Printf("INFO repaired startup path mode %s: %04o -> %04o", path, oldMode, mode)
	return nil
}

func startupModeBits(mode os.FileMode) os.FileMode {
	bits := mode.Perm()
	if mode&os.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if mode&os.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if mode&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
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
