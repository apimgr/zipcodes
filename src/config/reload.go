package config

import (
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

const configReloadInterval = 5 * time.Second

// ConfigReloadManager watches the complete file-backed configuration and keeps
// the last successfully parsed contents of each file for parse-error recovery.
type ConfigReloadManager struct {
	mu              sync.RWMutex
	path            string
	secretsPath     string
	assetsDir       string
	current         *ServerConfig
	lastGood        map[string][]byte
	snapshot        map[string]fileState
	pendingRestart  bool
	restartSettings []string
	onReload        func(oldConfig, newConfig *ServerConfig, changed []string)
	stop            chan struct{}
	done            chan struct{}
}

type fileState struct {
	modified time.Time
	size     int64
	mode     os.FileMode
	digest   [32]byte
}

func NewConfigReloadManager(path string, initial *ServerConfig, onReload func(oldConfig, newConfig *ServerConfig, changed []string)) *ConfigReloadManager {
	return NewConfigReloadManagerWithAssets(path, "", initial, onReload)
}

func NewConfigReloadManagerWithAssets(path, assetsDir string, initial *ServerConfig, onReload func(oldConfig, newConfig *ServerConfig, changed []string)) *ConfigReloadManager {
	secretsPath, err := projectpaths.ResolveAppFileTarget(filepath.Join(filepath.Dir(path), "secrets.yml"))
	if err != nil {
		secretsPath = filepath.Join(filepath.Dir(path), "secrets.yml")
	}
	return NewConfigReloadManagerWithResolvedPaths(path, secretsPath, assetsDir, initial, onReload)
}

// NewConfigReloadManagerWithResolvedPaths pins the configuration and secrets
// targets for the lifetime of the reload manager.
func NewConfigReloadManagerWithResolvedPaths(path, secretsPath, assetsDir string, initial *ServerConfig, onReload func(oldConfig, newConfig *ServerConfig, changed []string)) *ConfigReloadManager {
	manager := &ConfigReloadManager{
		path:        path,
		secretsPath: secretsPath,
		assetsDir:   assetsDir,
		current:     cloneConfig(initial),
		lastGood:    make(map[string][]byte),
		snapshot:    make(map[string]fileState),
		onReload:    onReload,
	}
	manager.primeLastGood()
	manager.snapshot = manager.fileSnapshot()
	return manager
}

func cloneConfig(source *ServerConfig) *ServerConfig {
	if source == nil {
		return DefaultConfig()
	}
	data, err := yaml.Marshal(source)
	if err != nil {
		copy := *source
		return &copy
	}
	copy := DefaultConfig()
	if err := yaml.Unmarshal(data, copy); err != nil {
		value := *source
		return &value
	}
	copy.Secrets = source.Secrets
	return copy
}

func (manager *ConfigReloadManager) primeLastGood() {
	for _, path := range manager.configFiles() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if _, err := decodeYAMLMap(data); err == nil {
			manager.lastGood[path] = data
		}
	}
	if data, err := os.ReadFile(manager.secretsPath); err == nil {
		if _, err := decodeSecretsConfig(data, manager.secretsPath); err == nil {
			manager.lastGood[manager.secretsPath] = data
		}
	}
}

func (manager *ConfigReloadManager) configFiles() []string {
	files := []string{manager.path}
	directory := projectpaths.ResolveConfigDropInDir(filepath.Dir(manager.path))
	entries, err := os.ReadDir(directory)
	if err != nil {
		return files
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() || (filepath.Ext(name) != ".yml" && filepath.Ext(name) != ".yaml") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".orig") {
			continue
		}
		path := filepath.Join(directory, name)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if info, err := os.Stat(resolved); err == nil && info.Mode().IsRegular() {
			files = append(files, path)
		}
	}
	sort.Strings(files[1:])
	return files
}

func (manager *ConfigReloadManager) watchedPaths() []string {
	paths := append(manager.configFiles(), manager.secretsPath)
	assets := manager.assetsDir
	paths = append(paths, projectpaths.ResolveConfigDropInDir(filepath.Dir(manager.path)))
	if assets != "" {
		paths = append(paths, assets)
		_ = filepath.WalkDir(assets, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry != nil {
				paths = append(paths, path)
			}
			return nil
		})
	}
	return paths
}

func (manager *ConfigReloadManager) fileSnapshot() map[string]fileState {
	snapshot := make(map[string]fileState)
	for _, path := range manager.watchedPaths() {
		if info, err := os.Stat(path); err == nil && (info.Mode().IsRegular() || info.IsDir()) {
			state := fileState{modified: info.ModTime(), size: info.Size(), mode: info.Mode()}
			if info.Mode().IsRegular() {
				if data, err := os.ReadFile(path); err == nil {
					state.digest = sha256.Sum256(data)
				}
			}
			snapshot[path] = state
		}
	}
	return snapshot
}

func snapshotsEqual(left, right map[string]fileState) bool {
	if len(left) != len(right) {
		return false
	}
	for path, state := range left {
		if right[path] != state {
			return false
		}
	}
	return true
}

// Reload checks watched files and publishes a newly merged config only when
// the complete reload succeeds. Unparseable files continue using their last
// known-good contents; a first-seen bad file is skipped.
func (manager *ConfigReloadManager) Reload() (bool, error) {
	manager.mu.Lock()
	nextSnapshot := manager.fileSnapshot()
	if snapshotsEqual(manager.snapshot, nextSnapshot) {
		manager.mu.Unlock()
		return false, nil
	}
	previous := cloneConfig(manager.current)
	next, err := manager.loadMerged()
	if err != nil {
		manager.mu.Unlock()
		return false, err
	}
	changed := configChanges(previous, next)
	if manager.assetsDir != "" && watchedAssetsChanged(manager.snapshot, nextSnapshot, manager.assetsDir) {
		changed = append(changed, "assets")
		sort.Strings(changed)
	}
	hot, restart := categorizeConfigChanges(changed)
	_ = hot
	if len(restart) > 0 {
		manager.pendingRestart = true
		manager.restartSettings = mergeSortedUnique(manager.restartSettings, restart)
		log.Printf("WARN config_change requires_restart=true settings=%q action=%q", strings.Join(restart, ","), "restart required")
	}
	manager.current = cloneConfig(next)
	manager.snapshot = nextSnapshot
	callback := manager.onReload
	mu.Lock()
	current = next
	mu.Unlock()
	manager.mu.Unlock()
	if callback != nil && len(changed) > 0 {
		callback(previous, cloneConfig(next), changed)
	}
	return true, nil
}

func watchedAssetsChanged(previous, next map[string]fileState, assetsDirectory string) bool {
	prefix := assetsDirectory + string(filepath.Separator)
	for path, state := range previous {
		if (path == assetsDirectory || strings.HasPrefix(path, prefix)) && next[path] != state {
			return true
		}
	}
	for path, state := range next {
		if (path == assetsDirectory || strings.HasPrefix(path, prefix)) && previous[path] != state {
			return true
		}
	}
	return false
}

func (manager *ConfigReloadManager) loadMerged() (*ServerConfig, error) {
	finishWarnings := beginInvalidTypeWarningScope()
	defer finishWarnings()
	if err := os.Chmod(projectpaths.ResolveConfigDropInDir(filepath.Dir(manager.path)), 0o700); err != nil && !os.IsNotExist(err) {
		log.Printf("Warning: could not secure config drop-in directory during reload: %v", err)
	}
	defaults := DefaultConfig()
	defaultData, err := yaml.Marshal(defaults)
	if err != nil {
		return nil, err
	}
	var defaultValues map[string]any
	if err := yaml.Unmarshal(defaultData, &defaultValues); err != nil {
		return nil, err
	}
	values := cloneYAMLMap(defaultValues)
	for _, path := range manager.configFiles() {
		var data []byte
		var err error
		pathInfo, pathInfoErr := os.Lstat(path)
		isSymlink := pathInfoErr == nil && pathInfo.Mode()&os.ModeSymlink != 0
		if !isSymlink {
			if secureErr := os.Chmod(path, 0o600); secureErr != nil && !os.IsNotExist(secureErr) {
				log.Printf("Warning: cannot secure configuration file %s during reload: %v", filepath.Base(path), secureErr)
				if old, ok := manager.lastGood[path]; ok {
					data, err = old, nil
				} else {
					continue
				}
			} else {
				data, err = os.ReadFile(path)
			}
		} else {
			data, err = os.ReadFile(path)
		}
		if err != nil {
			if old, ok := manager.lastGood[path]; ok {
				data = old
			} else if path == manager.path {
				continue
			} else {
				continue
			}
		}
		fileValues, parseErr := decodeYAMLMap(data)
		if parseErr != nil {
			if old, ok := manager.lastGood[path]; ok {
				data = old
				fileValues, parseErr = decodeYAMLMap(data)
				log.Printf("Warning: retaining last known-good configuration file %s after parse error", filepath.Base(path))
			} else {
				log.Printf("Warning: ignoring unparseable configuration file %s", filepath.Base(path))
				continue
			}
		} else {
			manager.lastGood[path] = append([]byte(nil), data...)
		}
		if parseErr == nil {
			normalizeEmailEventsSource(fileValues, path)
			mergeConfigMap(values, fileValues, defaultValues)
		}
	}
	values = expandConfigEnvironmentValues(values).(map[string]any)
	normalizeSMTPPort(values, configValidationSources(manager.path))
	values = NormalizeBooleanValuesWithSources(values, ServerConfig{}, defaults, configValidationSources(manager.path))
	mergedData, err := yaml.Marshal(values)
	if err != nil {
		return nil, err
	}
	next := DefaultConfig()
	if err := yaml.Unmarshal(mergedData, next); err != nil {
		return nil, fmt.Errorf("decode merged configuration")
	}
	secretPath := manager.secretsPath
	if err := os.Chmod(secretPath, 0o600); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("could not secure secrets file during reload: %w", err)
	}
	secretData, readErr := os.ReadFile(secretPath)
	if readErr != nil {
		if old, ok := manager.lastGood[secretPath]; ok {
			secrets, err := decodeSecretsConfig(old, secretPath)
			if err != nil {
				return nil, fmt.Errorf("decode last known-good secrets: %w", err)
			}
			next.Secrets = expandSecretsEnvironment(secrets)
		} else {
			next.Secrets = manager.current.Secrets
		}
	} else {
		secrets, parseErr := decodeSecretsConfig(secretData, secretPath)
		if parseErr != nil {
			line := secretsParseErrorLine(secretData)
			if old, ok := manager.lastGood[secretPath]; ok {
				secretData = old
				secrets, err = decodeSecretsConfig(secretData, secretPath)
				if err != nil {
					return nil, fmt.Errorf("decode last known-good secrets: %w", err)
				}
				log.Printf("ERROR: secrets.yml:%d is unparseable; retaining last known-good secrets", line)
			} else {
				secrets = manager.current.Secrets
				log.Printf("ERROR: secrets.yml:%d is unparseable; secrets are unavailable", line)
			}
		} else {
			manager.lastGood[secretPath] = append([]byte(nil), secretData...)
			if secrets.InvalidToken {
				log.Print("ERROR: invalid server.operator_token in secrets.yml; operator authentication is disabled")
			}
		}
		next.Secrets = expandSecretsEnvironment(secrets)
	}
	applySecretContactWebhookURLs(next, next.Secrets)
	applySecretDNSCredentials(next)
	if next.Secrets.Server.Database.URL != "" {
		next.Server.Database.URL = next.Secrets.Server.Database.URL
	}
	applySMTPEnvironment(next)
	validateConfigWithSources(next, manager.path)
	return next, nil
}

func configChanges(previous, next *ServerConfig) []string {
	left, right := make(map[string]any), make(map[string]any)
	flattenConfig(reflect.ValueOf(previous).Elem(), "", left)
	flattenConfig(reflect.ValueOf(next).Elem(), "", right)
	paths := make([]string, 0)
	for path, value := range right {
		if !reflect.DeepEqual(value, left[path]) {
			paths = append(paths, path)
		}
	}
	if !reflect.DeepEqual(previous.Secrets, next.Secrets) {
		paths = append(paths, "secrets")
	}
	sort.Strings(paths)
	return paths
}

func flattenConfig(value reflect.Value, prefix string, values map[string]any) {
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return
		}
		value = value.Elem()
	}
	typeOf := value.Type()
	if value.Kind() != reflect.Struct {
		values[strings.TrimSuffix(prefix, ".")] = value.Interface()
		return
	}
	for i := 0; i < value.NumField(); i++ {
		field := typeOf.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if tag == "-" {
			continue
		}
		if tag == "" {
			tag = field.Name
		}
		flattenConfig(value.Field(i), prefix+tag+".", values)
	}
}

func categorizeConfigChanges(changes []string) (hot, restart []string) {
	for _, setting := range changes {
		requiresRestart := setting == "server.port" || setting == "server.address" || setting == "server.daemonize" ||
			strings.HasPrefix(setting, "ssl.") || strings.HasPrefix(setting, "database.") ||
			strings.HasPrefix(setting, "server.ssl.") || strings.HasPrefix(setting, "db.")
		if requiresRestart {
			restart = append(restart, setting)
		} else {
			hot = append(hot, setting)
		}
	}
	return hot, restart
}

func mergeSortedUnique(existing, added []string) []string {
	values := make(map[string]struct{}, len(existing)+len(added))
	for _, value := range existing {
		values[value] = struct{}{}
	}
	for _, value := range added {
		values[value] = struct{}{}
	}
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func (manager *ConfigReloadManager) Current() *ServerConfig {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return cloneConfig(manager.current)
}

func (manager *ConfigReloadManager) PendingRestart() bool {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.pendingRestart
}

func (manager *ConfigReloadManager) RestartSettings() []string {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return append([]string(nil), manager.restartSettings...)
}

func (manager *ConfigReloadManager) ClearPendingRestart() {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.pendingRestart = false
	manager.restartSettings = nil
}

func (manager *ConfigReloadManager) Start() {
	manager.mu.Lock()
	if manager.stop != nil {
		manager.mu.Unlock()
		return
	}
	manager.stop = make(chan struct{})
	manager.done = make(chan struct{})
	stop, done := manager.stop, manager.done
	manager.mu.Unlock()
	go func() {
		ticker := time.NewTicker(configReloadInterval)
		defer ticker.Stop()
		defer close(done)
		for {
			select {
			case <-ticker.C:
				if _, err := manager.Reload(); err != nil {
					log.Printf("Warning: configuration reload failed: %v", err)
				}
			case <-stop:
				return
			}
		}
	}()
}

func (manager *ConfigReloadManager) Stop() {
	manager.mu.Lock()
	stop, done := manager.stop, manager.done
	if stop != nil {
		close(stop)
		manager.stop = nil
	}
	manager.mu.Unlock()
	if done != nil {
		<-done
	}
}
