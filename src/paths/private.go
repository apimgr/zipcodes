package paths

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

var readOnlyConfigWarnings sync.Map

// WarnReadOnlyConfigPathOnce reports a private configuration path that cannot
// be changed but is not group- or world-writable.
func WarnReadOnlyConfigPathOnce(path string) {
	key := filepath.Clean(path)
	if absolute, err := filepath.Abs(key); err == nil {
		key = absolute
	}
	if _, loaded := readOnlyConfigWarnings.LoadOrStore(key, struct{}{}); !loaded {
		log.Printf("Warning: using read-only private config file: %s", key)
	}
}

func securePrivateFile(path string, systemMode bool, serviceName string) error {
	return securePrivateFileWith(path, func(file string) error {
		return SecurePrivatePath(file, false, systemMode, serviceName)
	}, WarnReadOnlyConfigPathOnce)
}

func securePrivateFileWith(path string, secure func(string) error, warn func(string)) error {
	secureErr := secure(path)
	if secureErr == nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		return secureErr
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("secure private file %s: %w", path, secureErr)
	}
	warn(path)
	return nil
}

func secureDropInFileWith(path string, secure func(string) error, warn func(string)) error {
	if err := secure(path); err != nil {
		warn(path)
	}
	return nil
}

// SecureStartupPaths enforces private file permissions before configuration
// or secrets are read during process startup.
func SecureStartupPaths(configDir, dataDir string, systemMode bool, serviceName string) error {
	resolvedRoots := make([]string, 0, 2)
	for _, root := range []string{configDir, dataDir} {
		info, err := os.Lstat(root)
		if os.IsNotExist(err) {
			if err := os.MkdirAll(root, 0o700); err != nil {
				return fmt.Errorf("create startup directory %s: %w", root, err)
			}
			info, err = os.Lstat(root)
		}
		if err != nil {
			return fmt.Errorf("inspect startup directory %s: %w", root, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			root, err = filepath.EvalSymlinks(root)
			if err != nil {
				return fmt.Errorf("resolve startup directory %s: %w", root, err)
			}
			info, err = os.Stat(root)
			if err != nil {
				return fmt.Errorf("inspect startup directory target %s: %w", root, err)
			}
		}
		if !info.IsDir() {
			return fmt.Errorf("startup path %s must be a real directory", root)
		}
		resolvedRoots = append(resolvedRoots, root)
	}
	configDir, dataDir = resolvedRoots[0], resolvedRoots[1]
	dropInDir := ResolveConfigDropInDir(configDir, true)
	dropInInfo, err := os.Lstat(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect private config drop-in directory: %w", err)
	}
	if err == nil {
		if dropInInfo.Mode()&os.ModeSymlink != 0 {
			dropInDir, err = filepath.EvalSymlinks(dropInDir)
			if err != nil {
				return fmt.Errorf("resolve private config drop-in directory: %w", err)
			}
			dropInInfo, err = os.Stat(dropInDir)
			if err != nil {
				return fmt.Errorf("inspect private config drop-in target: %w", err)
			}
		}
		if !dropInInfo.IsDir() {
			return fmt.Errorf("private config drop-in path %s must be a real directory", dropInDir)
		}
		if err := SecurePrivatePath(dropInDir, true, systemMode, serviceName); err != nil {
			return fmt.Errorf("secure config drop-in directory: %w", err)
		}
	}
	if err == nil {
		if err := filepath.WalkDir(dropInDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 || info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				return SecurePrivatePath(path, true, systemMode, serviceName)
			}
			return secureDropInFileWith(path, func(file string) error {
				return securePrivateFile(file, systemMode, serviceName)
			}, func(file string) {
				log.Printf("Error: ignoring config drop-in %s because its permissions cannot be secured", file)
			})
		}); err != nil {
			return fmt.Errorf("secure config drop-in paths: %w", err)
		}
	}
	for _, file := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml")} {
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect private configuration file %s: %w", file, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			file, err = filepath.EvalSymlinks(file)
			if err != nil {
				return fmt.Errorf("resolve private configuration file %s: %w", file, err)
			}
			info, err = os.Stat(file)
			if err != nil {
				return fmt.Errorf("inspect private configuration target %s: %w", file, err)
			}
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("private configuration path %s is not a regular file", file)
		}
		if err := securePrivateFile(file, systemMode, serviceName); err != nil {
			return fmt.Errorf("secure private configuration file %s: %w", file, err)
		}
	}
	for _, directory := range []string{
		filepath.Join(configDir, "assets"), filepath.Join(configDir, "security"), filepath.Join(configDir, "ssl"), filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p"),
		filepath.Join(dataDir, "security"), filepath.Join(dataDir, "tor"), filepath.Join(dataDir, "i2p"),
	} {
		if err := securePrivateTree(directory, systemMode, serviceName); err != nil {
			return fmt.Errorf("secure private directory %s: %w", directory, err)
		}
	}
	return nil
}

func securePrivateTree(root string, systemMode bool, serviceName string) error {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		info, err = os.Stat(root)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("private path is not a directory")
		}
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return SecurePrivatePath(path, true, systemMode, serviceName)
		}
		return securePrivateFile(path, systemMode, serviceName)
	})
}
