package paths

import "path/filepath"

// ResolveConfigDropInDir returns the canonical configuration drop-in path.
func ResolveConfigDropInDir(configDir string) string {
	return filepath.Join(configDir, "server.d")
}
