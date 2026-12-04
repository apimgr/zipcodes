package paths

import (
	"log"
	"os"
	"path/filepath"
	"sync"
)

var dropInLayoutWarnings sync.Map

// ResolveConfigDropInDir selects the canonical config drop-in directory,
// migrating the legacy directory when requested and safe.
func ResolveConfigDropInDir(configDir string, migrate bool) string {
	current := filepath.Join(configDir, "server.d")
	legacy := filepath.Join(configDir, "yaml.d")
	_, currentErr := os.Lstat(current)
	_, legacyErr := os.Lstat(legacy)
	currentExists := currentErr == nil
	legacyExists := legacyErr == nil
	if currentExists {
		if legacyExists {
			warnDropInLayoutOnce(configDir, "ignoring legacy yaml.d because server.d also exists")
		}
		return current
	}
	if !legacyExists {
		return current
	}
	if migrate {
		if err := os.Rename(legacy, current); err == nil {
			return current
		}
		warnDropInLayoutOnce(configDir, "could not rename yaml.d; reading it as server.d")
		return legacy
	}
	warnDropInLayoutOnce(configDir, "using legacy yaml.d as server.d without renaming it")
	return legacy
}

func warnDropInLayoutOnce(configDir, message string) {
	key := filepath.Clean(configDir)
	if absolute, err := filepath.Abs(key); err == nil {
		key = absolute
	}
	if _, loaded := dropInLayoutWarnings.LoadOrStore(key, struct{}{}); !loaded {
		log.Printf("Warning: config drop-in layout at %s: %s", key, message)
	}
}
