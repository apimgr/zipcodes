package config

import (
	"fmt"
	"os"
	"path/filepath"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

// ResetFilesForAppReset atomically reduces configuration to database
// connection values and a stale node marker so an interrupted reset repeats.
func ResetFilesForAppReset(path string) error {
	serverValues := make(map[string]any)
	configSources := []string{path}
	dropins, err := configDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(path)))
	if err != nil {
		return fmt.Errorf("list configuration drop-ins for reset: %w", err)
	}
	configSources = append(configSources, dropins...)
	for _, source := range configSources {
		data, readErr := os.ReadFile(source)
		if os.IsNotExist(readErr) && source == path {
			continue
		}
		if readErr != nil {
			return fmt.Errorf("read connection settings from %s: %w", filepath.Base(source), readErr)
		}
		values, decodeErr := decodeConfigMap(data, source, false)
		if decodeErr != nil {
			return fmt.Errorf("parse connection settings from %s: %w", filepath.Base(source), decodeErr)
		}
		if db, ok := values["db"].(map[string]any); ok {
			mergeResetMap(serverValues, db)
		}
	}

	secretValues := make(map[string]any)
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	if data, readErr := os.ReadFile(secretsPath); readErr == nil {
		values, decodeErr := decodeConfigMap(data, secretsPath, false)
		if decodeErr != nil {
			return fmt.Errorf("parse connection secrets for reset: %w", decodeErr)
		}
		if db, ok := values["db"].(map[string]any); ok {
			moveResetSecret(db, secretValues, []string{"url"}, resetValuePresent)
			moveResetSecret(db, secretValues, []string{"token"}, resetValuePresent)
			moveResetSecret(db, secretValues, []string{"password"}, resetValuePresent)
			moveResetSecret(db, secretValues, []string{"cache", "url"}, resetValuePresent)
			moveResetSecret(db, secretValues, []string{"cache", "password"}, resetValuePresent)
		}
	} else if !os.IsNotExist(readErr) {
		return fmt.Errorf("read connection secrets for reset: %w", readErr)
	}

	moveResetSecret(serverValues, secretValues, []string{"url"}, func(value any) bool {
		text, ok := value.(string)
		return ok && databaseURLHasCredential(text)
	})
	moveResetSecret(serverValues, secretValues, []string{"token"}, resetValuePresent)
	moveResetSecret(serverValues, secretValues, []string{"password"}, resetValuePresent)
	moveResetSecret(serverValues, secretValues, []string{"cache", "url"}, func(value any) bool {
		text, ok := value.(string)
		return ok && databaseURLHasCredential(text)
	})
	moveResetSecret(serverValues, secretValues, []string{"cache", "password"}, resetValuePresent)

	secretData, err := yaml.Marshal(map[string]any{"db": secretValues})
	if err != nil {
		return fmt.Errorf("encode reset secrets: %w", err)
	}
	if err := writePrivateAtomic(secretsPath, secretData); err != nil {
		return fmt.Errorf("write reset secrets: %w", err)
	}
	serverData, err := yaml.Marshal(map[string]any{
		"db":     serverValues,
		"server": map[string]any{"spec_version": "0"},
	})
	if err != nil {
		return fmt.Errorf("encode reset configuration: %w", err)
	}
	if err := writePrivateAtomic(path, append([]byte(serverConfigHeader), serverData...)); err != nil {
		return fmt.Errorf("write reset configuration: %w", err)
	}
	return nil
}

// RemoveResetSpecVersion clears the stale node marker after every reset wipe
// has completed so the next ordinary startup records the current version.
func RemoveResetSpecVersion(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read reset configuration before removing marker: %w", err)
	}
	values, err := decodeConfigMap(data, path, false)
	if err != nil {
		return fmt.Errorf("parse reset configuration before removing marker: %w", err)
	}
	server, ok := values["server"].(map[string]any)
	if !ok {
		return fmt.Errorf("reset configuration has no server section")
	}
	delete(server, "spec_version")
	encoded, err := yaml.Marshal(values)
	if err != nil {
		return fmt.Errorf("encode reset configuration without marker: %w", err)
	}
	if err := writePrivateAtomic(path, append([]byte(serverConfigHeader), encoded...)); err != nil {
		return fmt.Errorf("remove reset specification marker: %w", err)
	}
	return nil
}

func RecordSpecVersion(path, version string) error {
	if !validConfigSpecVersion(version) {
		return fmt.Errorf("invalid specification version")
	}
	return persistSettingInFile(path, []string{"server", "spec_version"}, version, true)
}

func validConfigSpecVersion(version string) bool {
	if len(version) != 12 {
		return false
	}
	for _, digit := range version {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func mergeResetMap(destination, source map[string]any) {
	for key, value := range source {
		incoming, incomingMap := value.(map[string]any)
		current, currentMap := destination[key].(map[string]any)
		if incomingMap && currentMap {
			mergeResetMap(current, incoming)
			continue
		}
		if incomingMap {
			copy := make(map[string]any, len(incoming))
			mergeResetMap(copy, incoming)
			destination[key] = copy
			continue
		}
		destination[key] = value
	}
}

func moveResetSecret(source, destination map[string]any, path []string, keep func(any) bool) {
	if len(path) == 0 {
		return
	}
	current := source
	for _, name := range path[:len(path)-1] {
		next, ok := current[name].(map[string]any)
		if !ok {
			return
		}
		current = next
	}
	name := path[len(path)-1]
	value, ok := current[name]
	if !ok || !keep(value) {
		return
	}
	setResetMapValue(destination, path, value)
	delete(current, name)
}

func setResetMapValue(destination map[string]any, path []string, value any) {
	current := destination
	for _, name := range path[:len(path)-1] {
		next, ok := current[name].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[name] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func resetValuePresent(value any) bool {
	text, ok := value.(string)
	return ok && text != ""
}
