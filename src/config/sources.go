package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const serverConfigHeader = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n"

func getPath(root map[string]any, path []string) (any, bool) {
	var current any = root
	for _, key := range path {
		values, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = values[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func configDropins(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) || strings.HasSuffix(name, ".bak") {
			continue
		}
		path := filepath.Join(directory, name)
		info, statErr := os.Stat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if _, resolveErr := filepath.EvalSymlinks(path); resolveErr != nil {
			continue
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}
