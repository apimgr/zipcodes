package paths

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var readOnlyConfigWarnings sync.Map

// ResolveAppFileTarget resolves every existing symlink and preserves the
// target of a dangling file symlink without creating or replacing the link.
func ResolveAppFileTarget(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return resolveAppFileTarget(filepath.Clean(absolute), make(map[string]bool))
}

func resolveAppFileTarget(path string, seen map[string]bool) (string, error) {
	path = filepath.Clean(path)
	if seen[path] {
		return "", fmt.Errorf("symlink loop")
	}
	seen[path] = true
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(path), target)
			}
			return resolveAppFileTarget(target, seen)
		}
		return filepath.EvalSymlinks(path)
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	resolvedParent, err := resolveAppFileTarget(parent, seen)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}

// WarnReadOnlyConfigPathOnce reports a private path that cannot be changed but
// is inaccessible to group and others.
func WarnReadOnlyConfigPathOnce(path string) {
	key := filepath.Clean(path)
	if absolute, err := filepath.Abs(key); err == nil {
		key = absolute
	}
	if _, loaded := readOnlyConfigWarnings.LoadOrStore(key, struct{}{}); !loaded {
		log.Printf("Warning: using read-only private path: %s", key)
	}
}

func securePrivateFile(path string, systemMode bool, serviceName string) error {
	return securePrivateFileWith(path, systemMode, func(file *os.File) error {
		return securePrivateFileHandle(file, systemMode, serviceName)
	}, WarnReadOnlyConfigPathOnce)
}

func securePrivateFileWith(path string, systemMode bool, secure func(*os.File) error, warn func(string)) (result error) {
	file, err := openPrivateFile(path, systemMode)
	if err != nil {
		return fmt.Errorf("inspect private file %s: %w", path, err)
	}
	defer func() {
		if err := file.Close(); result == nil && err != nil {
			result = fmt.Errorf("close private file %s: %w", path, err)
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect opened private file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("private file path %s must be a regular file, found mode %s", path, info.Mode())
	}
	secureErr := secure(file)
	if secureErr == nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		return secureErr
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("secure private file %s: %w", path, secureErr)
	}
	warn(path)
	return nil
}

func securePrivateDirectory(path string, systemMode bool, serviceName string) error {
	return securePrivateDirectoryWith(path, systemMode, func(file *os.File) error {
		return securePrivateDirectoryHandle(file, systemMode, serviceName)
	})
}

func securePrivateDirectoryWith(path string, systemMode bool, secure func(*os.File) error) (result error) {
	return securePrivateDirectoryWithWarning(path, systemMode, secure, WarnReadOnlyConfigPathOnce)
}

func securePrivateDirectoryWithWarning(path string, systemMode bool, secure func(*os.File) error, warn func(string)) (result error) {
	file, err := openPrivateDirectory(path, systemMode)
	if err != nil {
		return fmt.Errorf("inspect private directory %s: %w", path, err)
	}
	defer func() {
		if err := file.Close(); result == nil && err != nil {
			result = fmt.Errorf("close private directory %s: %w", path, err)
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect opened private directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("private directory path %s must be a directory, found mode %s", path, info.Mode())
	}
	secureErr := secure(file)
	if secureErr == nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		return secureErr
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("secure private directory %s: %w", path, secureErr)
	}
	warn(path)
	return nil
}

func secureDropInFileWith(path string, secure func(string) error, warn func(string)) error {
	if err := secure(path); err != nil {
		warn(path)
		return fmt.Errorf("secure private config drop-in %s: %w", path, err)
	}
	return nil
}

// SecureStartupPaths enforces private file permissions before configuration
// or secrets are read during process startup.
func SecureStartupPaths(configDir, dataDir string, systemMode bool, serviceName string) error {
	return secureStartupPaths(configDir, dataDir, systemMode, serviceName, []string{
		defaultConfigDir(serviceName, systemMode),
		defaultDataDir(serviceName, systemMode),
	})
}

func secureStartupPaths(configDir, dataDir string, systemMode bool, serviceName string, ownedRoots []string) error {
	if err := secureContainerStartupParents(configDir, dataDir, systemMode, IsContainer()); err != nil {
		return err
	}
	resolvedRoots := make([]string, 0, 2)
	for _, root := range []string{configDir, dataDir} {
		resolved, err := ensureStartupDirectory(root, ownedRoots)
		if err != nil {
			return fmt.Errorf("startup path %s must be a directory: %w", root, err)
		}
		resolvedRoots = append(resolvedRoots, resolved)
	}
	configDir, dataDir = resolvedRoots[0], resolvedRoots[1]
	dropInDir := ResolveConfigDropInDir(configDir)
	_, err := os.Lstat(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect private config drop-in directory: %w", err)
	}
	if err == nil {
		dropInDir, err = ensureStartupDirectory(dropInDir, ownedRoots)
		if err != nil {
			return fmt.Errorf("private config drop-in path %s must be a directory: %w", dropInDir, err)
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
			linkPath := file
			file, err = ResolveAppFileTarget(file)
			if err != nil {
				return fmt.Errorf("resolve private configuration file %s: %w", linkPath, err)
			}
			logResolvedAppPath(linkPath, file)
			info, err = os.Stat(file)
			if os.IsNotExist(err) {
				continue
			}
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
		filepath.Join(configDir, "security"), filepath.Join(configDir, "ssl"), filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p"),
		filepath.Join(dataDir, "security"), filepath.Join(dataDir, "tor"), filepath.Join(dataDir, "i2p"),
	} {
		if err := securePrivateTree(directory, systemMode, serviceName, ownedRoots); err != nil {
			return fmt.Errorf("secure private directory %s: %w", directory, err)
		}
	}
	if err := secureOptionalPrivateAssetTree(filepath.Join(dataDir, "assets"), systemMode, serviceName, ownedRoots); err != nil {
		return fmt.Errorf("secure private branding assets: %w", err)
	}
	return nil
}

func secureContainerStartupParents(configDir, dataDir string, systemMode, container bool) error {
	if !systemMode || !container {
		return nil
	}
	seen := make(map[string]struct{}, 2)
	for _, appPath := range []string{configDir, dataDir} {
		root := containerBaseDirectory(appPath)
		if root == "" {
			continue
		}
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		if err := ensureContainerBaseDirectory(root); err != nil {
			return fmt.Errorf("secure container path root %s: %w", root, err)
		}
	}
	return nil
}

func containerBaseDirectory(appPath string) string {
	clean := filepath.Clean(appPath)
	for _, root := range []string{"/config", "/data"} {
		relative, err := filepath.Rel(root, clean)
		if err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
			return root
		}
	}
	return ""
}

func ensureContainerBaseDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("container path root is not a directory")
	}
	if info.Mode().Perm() != 0o755 {
		if err := os.Chmod(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func secureOptionalPrivateAssetTree(root string, systemMode bool, serviceName string, ownedRoots []string) error {
	_, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	resolved, err := ensureStartupDirectory(root, ownedRoots)
	if err != nil {
		log.Printf("WARN optional branding assets path %s is unavailable; branding assets disabled: %v", root, err)
		return nil
	}
	return securePrivateTree(resolved, systemMode, serviceName, ownedRoots)
}

func securePrivateTree(root string, systemMode bool, serviceName string, ownedRoots []string) error {
	_, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err = ensureStartupDirectory(root, ownedRoots)
	if err != nil {
		return err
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

func ensureStartupDirectory(path string, ownedRoots []string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return "", fmt.Errorf("create directory %s: %w", path, err)
		}
		log.Printf("INFO created startup directory: %s", path)
		return filepath.Clean(path), nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect directory %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := ResolveAppFileTarget(path)
		if err != nil {
			return "", fmt.Errorf("resolve directory link %s: %w", path, err)
		}
		logResolvedAppPath(path, target)
		info, err = os.Stat(target)
		if os.IsNotExist(err) {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return "", fmt.Errorf("create directory target %s: %w", target, err)
			}
			log.Printf("INFO created startup directory: %s", target)
			return filepath.Clean(target), nil
		}
		if err != nil {
			return "", fmt.Errorf("inspect directory target %s: %w", target, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("directory link %s targets a non-directory %s", path, target)
		}
		return filepath.Clean(target), nil
	}
	if info.IsDir() {
		return filepath.Clean(path), nil
	}
	if !info.Mode().IsRegular() || !pathInsideAnyRoot(path, ownedRoots) {
		return "", fmt.Errorf("%s is not a directory", path)
	}
	log.Printf("WARN removing regular file where an app directory belongs: %s", path)
	if err := os.Remove(path); err != nil {
		return "", fmt.Errorf("remove file where directory belongs %s: %w", path, err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", fmt.Errorf("create replacement directory %s: %w", path, err)
	}
	log.Printf("INFO created startup directory: %s", path)
	return filepath.Clean(path), nil
}

func pathInsideAnyRoot(path string, roots []string) bool {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for _, root := range roots {
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(filepath.Clean(absoluteRoot), filepath.Clean(absolutePath))
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
			return true
		}
	}
	return false
}

func logResolvedAppPath(path, target string) {
	if filepath.Clean(path) != filepath.Clean(target) {
		log.Printf("INFO: resolved app path %s -> %s", path, target)
	}
}
