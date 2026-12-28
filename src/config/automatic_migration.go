package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/ssl"
	"gopkg.in/yaml.v3"
)

const serverConfigHeader = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n"

var configurationMigrationDegraded atomic.Bool

// ConfigurationMigrationDegraded reports whether legacy configuration was retained after an unsafe migration.
func ConfigurationMigrationDegraded() bool {
	return configurationMigrationDegraded.Load()
}

var configSecretPaths = [][]string{
	{"server", "token"},
	{"server", "security", "encryption_key"},
	{"server", "security", "encryption_key_version"},
	{"server", "notifications", "email", "smtp", "password"},
	{"notify", "email", "smtp_password"},
	{"server", "cache", "password"},
	{"db", "password"},
	{"db", "token"},
	{"server", "pages", "contact", "captcha_secret_key"},
	{"server", "ssl", "letsencrypt", "dns_credentials"},
	{"data", "cve", "api_key"},
	{"backup", "encryption", "password"},
	{"server", "metrics", "auth", "tokens"},
	{"metrics", "loki", "token", "push"},
	{"metrics", "loki", "token", "pull"},
	{"metrics", "loki", "username"},
	{"metrics", "loki", "password"},
	{"metrics", "prometheus", "token"},
	{"metrics", "grafana", "token"},
}

// MigrateConfiguration renames legacy keys in their existing source files and moves
// credentials into secrets.yml. Invalid or read-only configurations remain unchanged.
func MigrateConfiguration(serverPath string, encryptionKeys ...[]byte) (bool, error) {
	configurationMigrationDegraded.Store(false)
	original, err := os.ReadFile(serverPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read server configuration for migration: %w", err)
	}
	server, err := decodeYAMLMap(original)
	if err != nil {
		log.Printf("Warning: configuration migration skipped: server.yml could not be parsed")
		return false, nil
	}
	if err := rejectDuplicateYAMLKeys(original); err != nil {
		log.Printf("Warning: configuration migration skipped: server.yml has duplicate keys")
		return false, nil
	}

	configDir := filepath.Dir(serverPath)
	dropinDir := projectpaths.ResolveConfigDropInDir(configDir, false)
	dropins, err := writableMigrationDropins(dropinDir)
	if err != nil {
		return false, err
	}
	validDropins := make([]string, 0, len(dropins))
	for _, path := range dropins {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			log.Printf("Warning: configuration migration skipped unreadable drop-in %s", filepath.Base(path))
			continue
		}
		if err := rejectDuplicateYAMLKeys(data); err != nil {
			log.Printf("Warning: configuration migration skipped: drop-in %s has duplicate keys", filepath.Base(path))
			continue
		}
		if _, parseErr := decodeYAMLMap(data); parseErr != nil {
			log.Printf("Warning: configuration migration skipped: drop-in %s could not be parsed", filepath.Base(path))
			continue
		}
		validDropins = append(validDropins, path)
	}
	dropins = validDropins

	serverChanged := false
	legacyWarnings := &legacyMigrationWarnings{}
	legacyScheduleWarningPaths := make(map[string][][]string)
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secretValues, err := readMigrationMap(secretsPath)
	if err != nil {
		log.Printf("Warning: configuration migration skipped: secrets.yml could not be parsed")
		return false, nil
	}
	originalSecretsData, err := os.ReadFile(secretsPath)
	if os.IsNotExist(err) {
		originalSecretsData = nil
	} else if err != nil {
		return false, err
	}
	originalSecretValues := cloneYAMLMap(secretValues)
	secretWarnings := &legacyMigrationWarnings{}
	if err := migrateLegacyKeys(secretValues, secretWarnings); err != nil {
		return false, err
	}
	secretChanged := !yamlMapsEqual(secretValues, originalSecretValues)
	if secretWarnings.schedule {
		legacyWarnings.schedule = true
		legacyScheduleWarningPaths[secretsPath] = secretWarnings.paths
	}
	secretSources := append([]string{serverPath}, dropins...)
	secretMaps := make(map[string]map[string]any, len(secretSources))
	originalDropinData := make(map[string][]byte, len(dropins))
	for _, sourcePath := range secretSources {
		data, readErr := os.ReadFile(sourcePath)
		if readErr != nil {
			return false, fmt.Errorf("read configuration source %s: %w", filepath.Base(sourcePath), readErr)
		}
		values, parseErr := decodeYAMLMap(data)
		if parseErr != nil {
			return false, nil
		}
		if sourcePath == serverPath {
			values = server
		} else {
			originalDropinData[sourcePath] = data
		}
		secretMaps[sourcePath] = values
	}
	originalMaps := make(map[string]map[string]any, len(secretMaps))
	for _, sourcePath := range secretSources {
		originalMaps[sourcePath] = cloneYAMLMap(secretMaps[sourcePath])
	}
	for _, sourcePath := range secretSources {
		var sourceWarnings legacyMigrationWarnings
		if err := migrateLegacyKeys(secretMaps[sourcePath], &sourceWarnings); err != nil {
			return false, err
		}
		if sourceWarnings.schedule {
			legacyWarnings.schedule = true
			legacyScheduleWarningPaths[sourcePath] = sourceWarnings.paths
		}
	}
	applyLegacyCanonicalPrecedence(secretMaps, originalMaps, secretSources, secretValues)
	server = secretMaps[serverPath]
	serverChanged = !yamlMapsEqual(server, mustDecodeYAMLMap(original))
	if legacyWarnings.schedule {
		for _, sourcePath := range secretSources {
			for _, path := range legacyScheduleWarningPaths[sourcePath] {
				logConfigValidationWarningAtPathWithSources(path, []string{sourcePath}, "Warning: invalid legacy schedule; retaining the value")
			}
		}
	}
	for index := len(secretSources) - 1; index >= 0; index-- {
		sourcePath := secretSources[index]
		values := secretMaps[sourcePath]
		if extractSecrets(values, secretValues) {
			secretChanged = true
			if sourcePath == serverPath {
				serverChanged = true
			}
		}
		secretMaps[sourcePath] = values
	}
	encryptionKey := []byte(nil)
	if len(encryptionKeys) > 0 {
		encryptionKey = encryptionKeys[0]
	}
	if len(encryptionKey) == 0 {
		if encoded, ok := getPath(secretValues, []string{"server", "security", "encryption_key"}); ok {
			if text, ok := encoded.(string); ok {
				encryptionKey, _ = hex.DecodeString(text)
			}
		}
	}
	beforeDNSServer := cloneYAMLMap(secretMaps[serverPath])
	beforeDNSSecrets := cloneYAMLMap(secretValues)
	dnsSources := make(map[string]map[string]any, len(secretMaps)+1)
	for sourcePath, values := range secretMaps {
		dnsSources[sourcePath] = values
	}
	dnsSources[secretsPath] = secretValues
	dnsOrder := append(append([]string(nil), secretSources...), secretsPath)
	legacyDNSChanged, legacyDNSErr := migrateLegacyDNSCredentials(dnsSources, dnsOrder, secretValues, encryptionKey)
	if legacyDNSErr != nil {
		configurationMigrationDegraded.Store(true)
		log.Printf("Error: legacy DNS credentials could not be migrated; configuration health is degraded")
		if backupErr := writeMigrationBackup(serverPath, original); backupErr != nil {
			log.Printf("Error: could not preserve server.yml migration backup")
			return false, nil
		}
	} else if legacyDNSChanged {
		secretChanged = secretChanged || !yamlMapsEqual(beforeDNSSecrets, secretValues)
		if !yamlMapsEqual(beforeDNSServer, secretMaps[serverPath]) {
			serverChanged = true
		}
		for index := len(secretSources) - 1; index >= 0; index-- {
			sourcePath := secretSources[index]
			if extractSecrets(secretMaps[sourcePath], secretValues) {
				secretChanged = true
				if sourcePath == serverPath {
					serverChanged = true
				}
			}
		}
	}
	if source, ok := secretMaps[serverPath]; ok {
		server = source
	}
	if hasPlainDNSCredentials(secretValues) && len(encryptionKey) != 32 {
		encryptionKey = make([]byte, 32)
		if _, err := rand.Read(encryptionKey); err != nil {
			return false, fmt.Errorf("generate encryption key for DNS credentials: %w", err)
		}
		putReplacementPath(secretValues, []string{"server", "security", "encryption_key"}, hex.EncodeToString(encryptionKey))
		putReplacementPath(secretValues, []string{"server", "security", "encryption_key_version"}, 1)
		secretChanged = true
	}
	dnsChanged, err := encryptMigratedDNSCredentials(secretValues, encryptionKey)
	if err != nil {
		return false, err
	}
	secretChanged = secretChanged || dnsChanged
	if secretChanged {
		serverChanged = serverChanged || !yamlMapsEqual(server, secretMaps[serverPath])
		server = secretMaps[serverPath]
	}

	changed := serverChanged || secretChanged
	for _, path := range dropins {
		if !yamlMapsEqual(secretMaps[path], mustDecodeYAMLMap(originalDropinData[path])) {
			changed = true
		}
	}
	if !changed && !legacyWarnings.schedule {
		return false, nil
	}
	if !migrationWritable(configDir, serverPath, secretsPath) {
		log.Printf("Warning: configuration migration skipped: configuration paths are read-only")
		return false, nil
	}
	backupSources := make(map[string][]byte)
	for _, path := range dropins {
		sourceChanged := !yamlMapsEqual(secretMaps[path], mustDecodeYAMLMap(originalDropinData[path]))
		if !sourceChanged && len(legacyScheduleWarningPaths[path]) == 0 {
			continue
		}
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm()&0o200 == 0 {
			log.Printf("Warning: configuration migration skipped: configuration paths are read-only")
			return false, nil
		}
		backupSources[path] = originalDropinData[path]
	}
	backupCreated := false
	if serverChanged {
		if err := writeMigrationBackup(serverPath, original); err != nil {
			return false, migrationReadOnly(err)
		}
	} else if len(legacyScheduleWarningPaths[serverPath]) > 0 {
		written, err := ensureMigrationBackup(serverPath, original)
		if err != nil {
			return false, migrationReadOnly(err)
		}
		backupCreated = backupCreated || written
	}
	backupPaths := make([]string, 0, len(backupSources))
	for path := range backupSources {
		backupPaths = append(backupPaths, path)
	}
	sort.Strings(backupPaths)
	for _, path := range backupPaths {
		if yamlMapsEqual(secretMaps[path], mustDecodeYAMLMap(originalDropinData[path])) && len(legacyScheduleWarningPaths[path]) > 0 {
			written, err := ensureMigrationBackup(path, backupSources[path])
			if err != nil {
				return false, migrationReadOnly(err)
			}
			backupCreated = backupCreated || written
		} else {
			if err := writeMigrationBackup(path, backupSources[path]); err != nil {
				return false, migrationReadOnly(err)
			}
		}
	}
	if secretChanged {
		payload := marshalMigration(secretValues)
		if len(originalSecretsData) > 0 {
			payload, err = migrationYAMLWithChanges(originalSecretsData, secretValues)
			if err != nil {
				return false, err
			}
			if err := writeMigrationBackup(secretsPath, originalSecretsData); err != nil {
				return false, migrationReadOnly(err)
			}
		}
		if err := writeMigrationAtomic(secretsPath, payload); err != nil {
			return false, migrationReadOnly(err)
		}
	}
	for _, path := range dropins {
		values := secretMaps[path]
		if !yamlMapsEqual(values, mustDecodeYAMLMap(originalDropinData[path])) {
			payload, err := migrationYAMLWithChanges(originalDropinData[path], values)
			if err != nil {
				return false, err
			}
			if err := writeMigrationAtomic(path, payload); err != nil {
				return false, migrationReadOnly(err)
			}
		}
	}
	if serverChanged {
		payload, err := migrationYAMLWithChanges(original, server)
		if err != nil {
			return false, err
		}
		if err := writeMigrationAtomic(serverPath, payload); err != nil {
			return false, migrationReadOnly(err)
		}
	}
	return changed || backupCreated, nil
}

type appSecretStore interface {
	GetAppSecret(string) (string, bool, error)
	SetAppSecret(string, string) error
}

// MigrateLegacyAppSecrets imports legacy rotation material before removing it from config files.
func MigrateLegacyAppSecrets(serverPath string, store appSecretStore) error {
	if store == nil {
		return fmt.Errorf("application secret store is unavailable")
	}
	dropins, err := migrationDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(serverPath), false))
	if err != nil {
		return err
	}
	paths := append([]string{serverPath}, dropins...)
	secretsPath := filepath.Join(filepath.Dir(serverPath), "secrets.yml")
	paths = append(paths, secretsPath)
	legacy := []struct{ source, target string }{
		{"installation_secret", "installation_secret"},
		{"installation_secret_previous", "installation_secret_previous"},
		{"installation_secret_previous_expires", "installation_secret_previous_until"},
		{"encryption_key_previous", "encryption_key_previous"},
		{"encryption_key_previous_expires", "encryption_key_previous_until"},
	}
	type fileValue struct {
		path     string
		values   map[string]any
		original []byte
		changed  bool
		readOnly bool
	}
	files := make([]fileValue, 0, len(paths))
	winners := make(map[string]string)
	for _, path := range paths {
		data, readErr := os.ReadFile(path)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			return readErr
		}
		values, parseErr := decodeYAMLMap(data)
		if parseErr != nil {
			continue
		}
		file := fileValue{path: path, values: values, original: data}
		if info, statErr := os.Lstat(path); statErr == nil {
			isTopLevel := filepath.Clean(path) == filepath.Clean(serverPath) || filepath.Clean(path) == filepath.Clean(secretsPath)
			file.readOnly = info.Mode()&os.ModeSymlink != 0 && !isTopLevel
		}
		for _, mapping := range legacy {
			value, ok := takePath(values, []string{"server", "security", mapping.source})
			if !ok {
				continue
			}
			file.changed = true
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				winners[mapping.target] = text
			}
		}
		files = append(files, file)
	}
	changed := false
	for _, file := range files {
		changed = changed || file.changed
	}
	if !changed {
		return nil
	}
	for _, mapping := range legacy {
		value, exists := winners[mapping.target]
		if !exists {
			continue
		}
		_, stored, getErr := store.GetAppSecret(mapping.target)
		if getErr != nil {
			return fmt.Errorf("read migrated app secret %s: %w", mapping.target, getErr)
		}
		if !stored {
			if err := store.SetAppSecret(mapping.target, value); err != nil {
				return fmt.Errorf("store migrated app secret %s: %w", mapping.target, err)
			}
		}
	}
	for _, file := range files {
		if !file.changed || file.readOnly {
			continue
		}
		if err := writeMigrationBackup(file.path, file.original); err != nil {
			return err
		}
		payload, err := migrationYAMLWithChanges(file.original, file.values)
		if err != nil {
			return err
		}
		if err := writeMigrationAtomic(file.path, payload); err != nil {
			return err
		}
	}
	return nil
}

func migrationDropins(directory string) ([]string, error) {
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
		_, resolveErr := filepath.EvalSymlinks(path)
		if resolveErr != nil {
			continue
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func writableMigrationDropins(directory string) ([]string, error) {
	paths, err := migrationDropins(directory)
	if err != nil {
		return nil, err
	}
	writable := make([]string, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() {
			writable = append(writable, path)
		}
	}
	return writable, nil
}

type legacyMigrationWarnings struct {
	schedule bool
	paths    [][]string
}

func migrateLegacyKeys(root map[string]any, warningFlags ...*legacyMigrationWarnings) error {
	for _, section := range []string{"tor", "i2p"} {
		legacyPath := []string{"server", section}
		legacy, ok := takePath(root, legacyPath)
		if !ok {
			continue
		}
		canonicalPath := []string{section}
		if canonical, exists := getPath(root, canonicalPath); exists {
			legacyMap, legacyIsMap := legacy.(map[string]any)
			canonicalMap, canonicalIsMap := canonical.(map[string]any)
			if legacyIsMap && canonicalIsMap {
				mergeMigrationMaps(canonicalMap, legacyMap)
			}
			continue
		}
		putPath(root, canonicalPath, legacy)
	}
	if value, ok := takePath(root, []string{"server", "backup", "retention"}); ok {
		putLegacyPath(root, []string{"backup", "retention"}, value)
	}
	if value, ok := takePath(root, []string{"server", "backup", "encryption_password"}); ok {
		putLegacyPath(root, []string{"backup", "encryption", "password"}, value)
	}
	for _, path := range [][]string{
		{"scheduler", "log_rotation", "compress"},
		{"scheduler", "tasks", "log_rotation", "compress"},
		{"server", "scheduler", "log_rotation", "compress"},
		{"server", "scheduler", "tasks", "log_rotation", "compress"},
	} {
		if value, ok := takePath(root, path); ok {
			_, globalExists := getPath(root, []string{"log", "compress"})
			_, auditExists := getPath(root, []string{"log", "audit", "compress"})
			if !globalExists && !auditExists {
				putPath(root, []string{"log", "compress"}, value)
			}
			if len(path) == 4 {
				if legacyTask, exists := getPath(root, path[:3]); exists {
					if taskValues, ok := legacyTask.(map[string]any); ok && len(taskValues) == 0 {
						takePath(root, path[:3])
					}
				}
			}
		}
	}
	if value, ok := takePath(root, []string{"server", "logging", "access_format"}); ok {
		if format, isString := value.(string); isString && format == "common" {
			value = "apache_common"
		}
		putPath(root, []string{"server", "logs", "access", "format"}, value)
	}
	if value, ok := takePath(root, []string{"server", "web", "cookie_consent", "message"}); ok {
		putPath(root, []string{"server", "privacy", "consent", "message"}, value)
	}
	if value, ok := takePath(root, []string{"server", "web", "cookie_consent", "policy_url"}); ok {
		putPath(root, []string{"server", "privacy", "consent", "policy", "url"}, value)
	}
	if value, ok := takePath(root, []string{"server", "security_headers", "hsts"}); ok {
		putPath(root, []string{"web", "hsts", "enabled"}, value)
	}
	if value, ok := takePath(root, []string{"server", "security_headers", "hsts_max_age"}); ok {
		putPath(root, []string{"web", "hsts", "max_age_seconds"}, value)
	}
	if value, ok := takePath(root, []string{"server", "security", "headers", "clear_site_data"}); ok {
		putPath(root, []string{"web", "headers", "clear_site_data"}, value)
	}
	for _, move := range []struct{ from, to string }{
		{"server.logging", "server.logs"},
		{"server.pidfile", "server.pid"},
		{"server.metrics", "metrics"},
		{"server.web", "web"},
		{"server.security.hsts", "web.hsts"},
		{"server.security.nel", "web.headers.nel"},
		{"server.security.csrf", "web.csrf"},
		{"server.csrf", "web.csrf"},
		{"server.admin.email", "server.contact.admin.email"},
		{"server.title", "server.branding.title"},
		{"server.description", "server.branding.description"},
		{"server.seo.opengraph.image", "server.seo.og_image"},
		{"server.seo.twitter.site", "server.seo.twitter_handle"},
		{"server.backup.retention", "backup.retention"},
		{"server.backup.encryption_password", "backup.encryption.password"},
		{"server.branding.logo_url", "server.branding.logo"},
		{"server.branding.favicon_url", "server.branding.favicon"},
		{"server.branding.primary_color", "web.ui.accent"},
		{"web.favicon_url", "server.branding.favicon"},
		{"web.ui.favicon", "server.branding.favicon"},
		{"web.ui.logo", "server.branding.logo"},
		{"server.admin.path", ""},
		{"server.admin.password", ""},
		{"server.admin.token", ""},
		{"server.admin.username", ""},
		{"server.admin.two_factor", ""},
		{"server.branding.theme_color", ""},
		{"server.branding.source_code_url", ""},
		{"server.seo.enabled", ""},
		{"server.seo.sitemap.enabled", ""},
		{"server.seo.feed.enabled", ""},
		{"server.seo.opengraph.description", ""},
		{"server.web.cookie_consent.enabled", ""},
		{"web.cookie_consent.enabled", ""},
		{"server.mcp", ""},
		{"server.maintenance_mode", ""},
		{"server.i18n.auto_detect", ""},
		{"server.i18n.rtl_languages", ""},
		{"server.i18n.show_selector", ""},
		{"server.i18n.translations_dir", ""},
		{"server.geoip.dir", ""},
		{"server.geoip.databases", ""},
		{"server.geoip.country_mode", ""},
		{"server.geoip.enabled", ""},
		{"server.database.sqlite", ""},
		{"server.database.cache.enabled", ""},
		{"server.database.cache.offline_mode", ""},
		{"server.metrics.endpoint", ""},
		{"server.notifications.email_enabled", ""},
		{"server.notifications.webhook_enabled", ""},
		{"server.secret_key", ""},
		{"web.permissions_policy", ""},
		{"web.honor_dnt", ""},
		{"web.robots.ai_bots", ""},
	} {
		if move.to == "" {
			takePath(root, strings.Split(move.from, "."))
			continue
		}
		if value, ok := takePath(root, strings.Split(move.from, ".")); ok {
			if move.from == "server.seo.opengraph.image" || move.from == "server.seo.twitter.site" {
				if existing, exists := getPath(root, strings.Split(move.to, ".")); exists && !emptyMigrationValue(existing) {
					continue
				}
				putReplacementPath(root, strings.Split(move.to, "."), value)
				continue
			}
			putLegacyPath(root, strings.Split(move.to, "."), value)
		}
	}
	if value, ok := takePath(root, []string{"server", "seo", "default_title"}); ok {
		if current, exists := getPath(root, []string{"server", "branding", "title"}); !exists || emptyMigrationValue(current) {
			putReplacementPath(root, []string{"server", "branding", "title"}, value)
		}
	}
	if value, ok := takePath(root, []string{"server", "seo", "default_description"}); ok {
		if current, exists := getPath(root, []string{"server", "branding", "description"}); !exists || emptyMigrationValue(current) {
			putReplacementPath(root, []string{"server", "branding", "description"}, value)
		}
	}
	if value, ok := takePath(root, []string{"server", "branding", "footer_text"}); ok {
		putPath(root, []string{"server", "branding", "content", "footer"}, map[string]any{"format": "html", "body": "<p>" + html.EscapeString(fmt.Sprint(value)) + "</p>"})
	}
	if value, ok := takePath(root, []string{"web", "footer", "custom_html"}); ok {
		putPath(root, []string{"server", "branding", "content", "footer"}, map[string]any{"format": "html", "body": value})
	}
	for _, page := range []string{"about", "privacy", "terms"} {
		if value, ok := takePath(root, []string{"server", "pages", page, "content"}); ok {
			putPath(root, []string{"server", "branding", "content", page}, map[string]any{"format": "md", "body": value})
			if pageConfig, ok := getPath(root, []string{"server", "pages", page}); ok {
				if values, ok := pageConfig.(map[string]any); ok && len(values) == 0 {
					takePath(root, []string{"server", "pages", page})
				}
			}
			if pages, ok := getPath(root, []string{"server", "pages"}); ok {
				if values, ok := pages.(map[string]any); ok && len(values) == 0 {
					takePath(root, []string{"server", "pages"})
				}
			}
		}
	}
	takePath(root, []string{"server", "security_headers"})
	takePath(root, []string{"server", "security", "headers"})
	migrateLegacySchedulerKeys(root)
	if legacy, ok := getPath(root, []string{"server", "schedule"}); ok {
		if schedules, ok := legacy.(map[string]any); ok {
			defaults := DefaultConfig().Server.Scheduler.Tasks
			for id, value := range schedules {
				if _, known := defaults[id]; !known {
					recordLegacyScheduleWarning(warningFlags, []string{"server", "schedule", id})
					continue
				}
				schedule, ok := value.(string)
				if !ok || strings.TrimSpace(schedule) == "" {
					recordLegacyScheduleWarning(warningFlags, []string{"server", "schedule", id})
					continue
				}
				canonical := []string{"scheduler", id, "schedule"}
				if _, exists := getPath(root, canonical); !exists {
					putPath(root, canonical, schedule)
				}
				delete(schedules, id)
			}
			if len(schedules) == 0 {
				takePath(root, []string{"server", "schedule"})
			}
		} else if !emptyMigrationValue(legacy) {
			recordLegacyScheduleWarning(warningFlags, []string{"server", "schedule"})
		}
	}
	legacyServerDatabase, hasLegacyServerDatabase := takePath(root, []string{"server", "database"})
	legacyDatabase, hasLegacyDatabase := takePath(root, []string{"database"})
	if hasLegacyServerDatabase || hasLegacyDatabase {
		canonical, _ := getPath(root, []string{"db"})
		merged, _ := canonical.(map[string]any)
		if merged == nil {
			merged = map[string]any{}
		}
		if values, ok := legacyServerDatabase.(map[string]any); ok {
			normalizeLegacyDatabaseMap(values, false)
			mergeMigrationMaps(merged, values)
		}
		if values, ok := legacyDatabase.(map[string]any); ok {
			normalizeLegacyDatabaseMap(values, true)
			mergeMigrationMaps(merged, values)
		}
		putReplacementPath(root, []string{"db"}, merged)
	}
	if value, ok := takePath(root, []string{"server", "https_port"}); ok {
		port, portOK := getPath(root, []string{"server", "port"})
		portString, isString := port.(string)
		if !isString {
			if number, ok := port.(int); ok {
				portString = fmt.Sprint(number)
				isString = true
			}
		}
		https, httpsOK := integerValue(value)
		if portOK && isString && !strings.Contains(portString, ",") && httpsOK && https > 0 {
			putReplacementPath(root, []string{"server", "port"}, fmt.Sprintf("%s,%d", portString, https))
		}
	}
	for _, old := range []string{"server.ssl.letsencrypt.validated_at", "server.ssl.letsencrypt.domain", "web.llms.enabled"} {
		takePath(root, strings.Split(old, "."))
	}
	if privacy, ok := getPath(root, []string{"server", "privacy"}); ok {
		if privacyMap, ok := privacy.(map[string]any); ok {
			delete(privacyMap, "content")
		}
	}
	for _, removed := range []string{
		"server.schedule.enabled",
		"server.scheduler.enabled",
		"server.rate_limit.enabled",
		"server.rate_limit.requests",
		"server.rate_limit.window",
		"server.rate_limit.auth",
		"server.limits.auth",
		"server.logs.include_debug",
	} {
		takePath(root, strings.Split(removed, "."))
	}
	if legacy, ok := takePath(root, []string{"server", "rate_limit"}); ok {
		if legacyValues, ok := legacy.(map[string]any); ok {
			canonical, _ := getPath(root, []string{"limit"})
			if canonicalValues, ok := canonical.(map[string]any); ok {
				merged := cloneYAMLMap(canonicalValues)
				mergeMigrationMaps(merged, legacyValues)
				legacyValues = merged
			}
			putReplacementPath(root, []string{"limit"}, legacyValues)
		}
	}
	migrateLegacyLoggingKeys(root)
	migrateLegacySyslogTLSKeys(root)
	migrateLegacyNotifications(root)
	migrateLegacyMetricsKeys(root)
	if admin, ok := getPath(root, []string{"server", "admin"}); ok {
		if adminMap, ok := admin.(map[string]any); ok && len(adminMap) == 0 {
			takePath(root, []string{"server", "admin"})
		}
	}
	if tasks, ok := getPath(root, []string{"server", "scheduler", "tasks"}); ok {
		if taskMap, ok := tasks.(map[string]any); ok {
			defaults := DefaultConfig().Server.Scheduler.Tasks
			for name, raw := range taskMap {
				if task, ok := raw.(map[string]any); ok {
					for key := range task {
						if key != "enabled" && key != "schedule" && key != "retry_on_fail" && key != "retry_delay" && key != "timeout" {
							delete(task, key)
						}
					}
					if builtin, exists := defaults[name]; exists && taskMatchesDefault(task, builtin.Enabled, builtin.Schedule) {
						delete(taskMap, name)
						continue
					}
					taskMap[name] = task
				}
			}
			if len(taskMap) == 0 {
				takePath(root, []string{"server", "scheduler", "tasks"})
			}
		}
	}
	return nil
}

func migrateLegacySyslogTLSKeys(root map[string]any) {
	legacy, ok := takePath(root, []string{"log", "syslog", "tls"})
	if !ok {
		return
	}
	values, ok := legacy.(map[string]any)
	if !ok {
		return
	}
	for oldName, newName := range map[string]string{
		"verify_peer": "tls_verify_peer", "ca_file": "tls_ca_file",
		"client_cert_file": "tls_client_cert_file", "client_key_file": "tls_client_key_file",
	} {
		if value, exists := values[oldName]; exists {
			if _, canonicalExists := getPath(root, []string{"log", "syslog", newName}); !canonicalExists {
				putLegacyPath(root, []string{"log", "syslog", newName}, value)
			}
		}
	}
}

func migrateLegacySchedulerKeys(root map[string]any) {
	knownTasks := DefaultConfig().Server.Scheduler.Tasks
	moveTasks := func(tasks map[string]any, legacyPath []string) {
		for name, value := range tasks {
			defaultTask, known := knownTasks[name]
			if !known {
				continue
			}
			if task, isMap := value.(map[string]any); isMap {
				for key := range task {
					if key != "enabled" && key != "schedule" && key != "retry_on_fail" && key != "retry_delay" && key != "timeout" {
						delete(task, key)
					}
				}
			}
			if task, isMap := value.(map[string]any); isMap && taskMatchesDefault(task, defaultTask.Enabled, defaultTask.Schedule) {
				delete(tasks, name)
				continue
			}
			putSchedulerValue(root, name, value)
			delete(tasks, name)
		}
		if len(tasks) == 0 {
			takePath(root, legacyPath)
		}
	}
	if tasks, ok := getPath(root, []string{"scheduler", "tasks"}); ok {
		if values, valid := tasks.(map[string]any); valid {
			moveTasks(values, []string{"scheduler", "tasks"})
		}
	}
	if legacy, ok := getPath(root, []string{"server", "scheduler"}); ok {
		if values, valid := legacy.(map[string]any); valid {
			for _, key := range []string{"timezone", "catch_up_window"} {
				if value, exists := values[key]; exists {
					putSchedulerValue(root, key, value)
					delete(values, key)
				}
			}
			if tasks, exists := values["tasks"].(map[string]any); exists {
				moveTasks(tasks, []string{"server", "scheduler", "tasks"})
				if len(tasks) == 0 {
					delete(values, "tasks")
				}
			}
			moveTasks(values, []string{"server", "scheduler"})
			if len(values) == 0 {
				takePath(root, []string{"server", "scheduler"})
			}
		}
	}
}

func putSchedulerValue(root map[string]any, name string, value any) {
	scheduler, ok := getPath(root, []string{"scheduler"})
	if !ok {
		scheduler = map[string]any{}
		putLegacyPath(root, []string{"scheduler"}, scheduler)
	}
	schedulerMap, ok := scheduler.(map[string]any)
	if !ok {
		return
	}
	if legacyTask, isMap := value.(map[string]any); isMap {
		if existing, exists := schedulerMap[name]; exists {
			canonicalTask, canonicalIsMap := existing.(map[string]any)
			if !canonicalIsMap {
				return
			}
			for key, legacyValue := range legacyTask {
				if _, canonicalExists := canonicalTask[key]; !canonicalExists {
					canonicalTask[key] = legacyValue
				}
			}
			return
		}
	}
	if _, exists := schedulerMap[name]; !exists {
		schedulerMap[name] = value
	}
}

func migrateLegacyNotifications(root map[string]any) {
	canonical, _ := getPath(root, []string{"notify"})
	canonicalMap, ok := canonical.(map[string]any)
	if !ok {
		canonicalMap = map[string]any{}
	}
	legacyPaths := [][]string{{"server", "notifications"}, {"server", "email"}}
	for _, path := range legacyPaths {
		legacy, exists := takePath(root, path)
		if !exists {
			continue
		}
		values, valid := legacy.(map[string]any)
		if !valid {
			continue
		}
		normalizeNotifyMap(values)
		mergeMigrationMaps(canonicalMap, values)
	}
	if existing, ok := getPath(root, []string{"notify"}); ok {
		if values, isMap := existing.(map[string]any); isMap {
			normalizeNotifyMap(values)
			mergeMigrationMaps(values, canonicalMap)
			canonicalMap = values
		}
	}
	if len(canonicalMap) > 0 {
		putLegacyPath(root, []string{"notify"}, canonicalMap)
	}
}

func normalizeNotifyMap(values map[string]any) {
	email, ok := values["email"].(map[string]any)
	if !ok {
		return
	}
	for oldName, newName := range map[string]string{
		"smtp.host": "smtp_host", "smtp.port": "smtp_port", "smtp.username": "smtp_username", "smtp.tls": "smtp_tls", "smtp.password": "smtp_password",
		"from.name": "from_name", "from.email": "from_email",
	} {
		parts := strings.Split(oldName, ".")
		nested, exists := email[parts[0]].(map[string]any)
		if !exists {
			continue
		}
		if value, exists := nested[parts[1]]; exists {
			if _, canonicalExists := email[newName]; !canonicalExists {
				email[newName] = value
			}
			delete(nested, parts[1])
		}
		if len(nested) == 0 {
			delete(email, parts[0])
		}
	}
	if events, exists := email["events"].(map[string]any); exists {
		knownEvents := map[string]struct{}{
			"startup": {}, "shutdown": {}, "backup_complete": {}, "backup_failed": {},
			"ssl_expiring": {}, "ssl_renewed": {}, "ssl_renewal_failed": {}, "security_alert": {},
			"ip_blocked": {}, "scheduler_error": {}, "update_available": {}, "update_installed": {},
			"update_failed": {}, "update_staged": {},
		}
		for name := range knownEvents {
			if value, exists := events[name]; exists {
				canonical := "events_" + name
				if _, exists := email[canonical]; !exists {
					email[canonical] = value
				}
				delete(events, name)
			}
		}
		if len(events) == 0 {
			delete(email, "events")
		}
	}
}

func migrateLegacyLoggingKeys(root map[string]any) {
	legacy, ok := takePath(root, []string{"server", "logs"})
	if !ok {
		return
	}
	legacyMap, ok := legacy.(map[string]any)
	if !ok {
		return
	}
	for kind, raw := range legacyMap {
		file, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if value, exists := file["format"]; exists {
			delete(file, "format")
			if _, canonicalExists := file["type"]; !canonicalExists {
				file["type"] = value
			}
		}
		if value, exists := file["filename"]; exists {
			delete(file, "filename")
			if _, canonicalExists := file["file"]; !canonicalExists {
				file["file"] = value
			}
		}
		legacyMap[kind] = file
	}
	if defaults, ok := legacyMap["defaults"].(map[string]any); ok {
		delete(legacyMap, "defaults")
		for _, key := range []string{"custom", "rotate", "keep"} {
			if value, exists := defaults[key]; exists {
				if _, canonicalExists := legacyMap[key]; !canonicalExists {
					legacyMap[key] = value
				}
			}
		}
	}
	if remote, ok := legacyMap["remote"].(map[string]any); ok {
		delete(legacyMap, "remote")
		if syslog, exists := remote["syslog"]; exists {
			if _, canonicalExists := legacyMap["syslog"]; !canonicalExists {
				legacyMap["syslog"] = syslog
			}
		}
		if loki, exists := remote["loki"]; exists {
			migrateLokiSettings(root, loki)
		}
	}
	putLegacyPath(root, []string{"log"}, legacyMap)
}

func migrateLegacyMetricsKeys(root map[string]any) {
	if legacy, ok := takePath(root, []string{"log", "remote", "loki"}); ok {
		migrateLokiSettings(root, legacy)
	}
	if value, ok := getPath(root, []string{"metrics", "loki", "token"}); ok {
		if _, isMap := value.(map[string]any); !isMap {
			takePath(root, []string{"metrics", "loki", "token"})
			putLegacyPath(root, []string{"metrics", "loki", "token", "push"}, value)
		}
	}
	if value, ok := takePath(root, []string{"metrics", "loki", "push_url"}); ok {
		putLegacyPath(root, []string{"metrics", "loki", "url"}, value)
	}
	if value, ok := takePath(root, []string{"metrics", "loki", "tenant_id"}); ok {
		putLegacyPath(root, []string{"metrics", "loki", "tenant"}, value)
	}
	if value, ok := takePath(root, []string{"metrics", "loki", "auth_bearer_token"}); ok {
		putLegacyPath(root, []string{"metrics", "loki", "token", "push"}, value)
	}
	if legacy, ok := takePath(root, []string{"metrics", "auth", "tokens"}); ok {
		if tokens, ok := legacy.(map[string]any); ok {
			for name, value := range tokens {
				switch name {
				case "prometheus", "grafana":
					putLegacyPath(root, []string{"metrics", name, "token"}, value)
				case "loki":
					putLegacyPath(root, []string{"metrics", "loki", "token", "pull"}, value)
				}
			}
		}
	}
	if value, ok := takePath(root, []string{"metrics", "auth", "allow_unauthenticated"}); ok {
		putLegacyPath(root, []string{"metrics", "allow_unauthenticated"}, value)
	}
}

func migrateLokiSettings(root map[string]any, raw any) {
	legacy, ok := raw.(map[string]any)
	if !ok {
		return
	}
	canonical := map[string]any{}
	for _, key := range []string{"enabled", "debug", "labels", "environment"} {
		if value, exists := legacy[key]; exists {
			canonical[key] = value
		}
	}
	if value, exists := legacy["push_url"]; exists {
		canonical["url"] = value
	}
	if value, exists := legacy["url"]; exists {
		canonical["url"] = value
	}
	if value, exists := legacy["tenant_id"]; exists {
		canonical["tenant"] = value
	}
	if value, exists := legacy["tenant"]; exists {
		canonical["tenant"] = value
	}
	if auth, ok := legacy["auth"].(map[string]any); ok {
		if value, exists := auth["bearer_token"]; exists {
			putLegacyPath(root, []string{"metrics", "loki", "token", "push"}, value)
		}
		if value, exists := auth["username"]; exists {
			putLegacyPath(root, []string{"metrics", "loki", "username"}, value)
		}
		if value, exists := auth["password"]; exists {
			putLegacyPath(root, []string{"metrics", "loki", "password"}, value)
		}
	}
	if value, exists := legacy["username"]; exists {
		putLegacyPath(root, []string{"metrics", "loki", "username"}, value)
	}
	if value, exists := legacy["password"]; exists {
		putLegacyPath(root, []string{"metrics", "loki", "password"}, value)
	}
	putLegacyPath(root, []string{"metrics", "loki"}, canonical)
}

func recordLegacyScheduleWarning(warnings []*legacyMigrationWarnings, path []string) {
	if len(warnings) > 0 && warnings[0] != nil {
		warnings[0].schedule = true
		warnings[0].paths = append(warnings[0].paths, path)
		return
	}
	log.Printf("Warning: invalid legacy schedule entry %q", strings.Join(path, "."))
}

func normalizeLegacyDatabaseMap(values map[string]any, flattenPrimary bool) {
	if flattenPrimary {
		if primary, ok := values["primary"].(map[string]any); ok {
			delete(values, "primary")
			mergeMigrationMaps(values, primary)
		}
	}
	if driver, ok := values["type"]; ok {
		delete(values, "type")
		if _, exists := values["driver"]; !exists {
			values["driver"] = driver
		}
	}
}

func applyLegacyCanonicalPrecedence(sources, originals map[string]map[string]any, order []string, secrets map[string]any) {
	canonicalGlobalCompression := false
	canonicalAuditCompression := false
	for _, sourcePath := range order {
		if _, exists := getPath(originals[sourcePath], []string{"log", "compress"}); exists {
			canonicalGlobalCompression = true
		}
		if _, exists := getPath(originals[sourcePath], []string{"log", "audit", "compress"}); exists {
			canonicalAuditCompression = true
		}
	}
	if canonicalAuditCompression && !canonicalGlobalCompression {
		for _, sourcePath := range order {
			if hasLegacyLogCompression(originals[sourcePath]) {
				takePath(sources[sourcePath], []string{"log", "compress"})
			}
		}
	}
	type rename struct{ destination []string }
	renames := []rename{
		{[]string{"log"}},
		{[]string{"server", "privacy", "consent", "message"}},
		{[]string{"server", "privacy", "consent", "policy", "url"}},
		{[]string{"web", "hsts", "enabled"}},
		{[]string{"web", "hsts", "max_age_seconds"}},
		{[]string{"web", "hsts"}},
		{[]string{"web", "headers", "nel"}},
		{[]string{"web", "headers", "clear_site_data"}},
		{[]string{"server", "csrf"}},
		{[]string{"server", "contact", "admin", "email"}},
		{[]string{"server", "branding", "title"}},
		{[]string{"server", "branding", "description"}},
		{[]string{"server", "seo", "og_image"}},
		{[]string{"server", "seo", "twitter_handle"}},
		{[]string{"backup", "retention"}},
		{[]string{"backup", "encryption", "password"}},
		{[]string{"server", "branding", "logo"}},
		{[]string{"server", "branding", "favicon"}},
		{[]string{"web", "ui", "accent"}},
		{[]string{"server", "branding", "content", "footer"}},
		{[]string{"server", "branding", "content", "about"}},
		{[]string{"server", "branding", "content", "privacy"}},
		{[]string{"server", "branding", "content", "terms"}},
		{[]string{"server", "database"}},
		{[]string{"server", "port"}},
		{[]string{"server", "ssl", "letsencrypt", "dns_provider"}},
	}
	for _, sourcePath := range order {
		current := sources[sourcePath]
		for _, item := range renames {
			applyLegacyPrecedenceAtPath(current, originals[sourcePath], originals, order, secrets, item.destination)
		}
		for id := range DefaultConfig().Server.Scheduler.Tasks {
			path := []string{"scheduler", id, "schedule"}
			applyLegacyPrecedenceAtPath(current, originals[sourcePath], originals, order, nil, path)
		}
	}
}

func hasLegacyLogCompression(root map[string]any) bool {
	for _, path := range [][]string{
		{"scheduler", "log_rotation", "compress"},
		{"scheduler", "tasks", "log_rotation", "compress"},
		{"server", "scheduler", "log_rotation", "compress"},
		{"server", "scheduler", "tasks", "log_rotation", "compress"},
	} {
		if _, exists := getPath(root, path); exists {
			return true
		}
	}
	return false
}

func applyLegacyPrecedenceAtPath(current, original map[string]any, originals map[string]map[string]any, order []string, secrets map[string]any, path []string) {
	migrated, exists := getPath(current, path)
	if !exists {
		return
	}
	local, localExists := getPath(original, path)
	var canonical any
	canonicalExists := false
	for _, sourcePath := range order {
		if value, ok := getPath(originals[sourcePath], path); ok {
			canonical = overlayMigrationValues(canonical, value)
			canonicalExists = true
		}
	}
	if secrets != nil {
		if value, ok := getPath(secrets, path); ok {
			canonical = overlayMigrationValues(canonical, value)
			canonicalExists = true
		}
	}
	candidate := migrated
	candidateExists := true
	if canonicalExists {
		candidate, candidateExists = removeMigrationOverrides(candidate, canonical)
	}
	if localExists {
		if emptyMigrationValue(local) && emptyMigrationValue(canonical) && legacySEODefaultFillsPath(original, path) {
			candidate = migrated
			candidateExists = true
		} else {
			candidate = overlayMigrationValues(candidate, local)
			candidateExists = true
		}
	}
	if candidateExists {
		putReplacementPath(current, path, candidate)
	} else {
		takePath(current, path)
	}
}

func legacySEODefaultFillsPath(original map[string]any, path []string) bool {
	var defaultPath, directLegacyPath []string
	switch strings.Join(path, ".") {
	case "server.branding.title":
		defaultPath = []string{"server", "seo", "default_title"}
		directLegacyPath = []string{"server", "title"}
	case "server.branding.description":
		defaultPath = []string{"server", "seo", "default_description"}
		directLegacyPath = []string{"server", "description"}
	default:
		return false
	}
	if _, exists := getPath(original, directLegacyPath); exists {
		return false
	}
	value, exists := getPath(original, defaultPath)
	return exists && !emptyMigrationValue(value)
}

func removeMigrationOverrides(value, overrides any) (any, bool) {
	overrideMap, overrideIsMap := overrides.(map[string]any)
	valueMap, valueIsMap := value.(map[string]any)
	if !overrideIsMap || !valueIsMap {
		return nil, false
	}
	result := cloneYAMLMap(valueMap)
	for key, override := range overrideMap {
		current, exists := result[key]
		if !exists {
			continue
		}
		if _, nested := override.(map[string]any); nested {
			if updated, keep := removeMigrationOverrides(current, override); keep {
				result[key] = updated
			} else {
				delete(result, key)
			}
		} else {
			delete(result, key)
		}
	}
	if len(result) == 0 {
		return nil, false
	}
	return result, true
}

func overlayMigrationValues(base, override any) any {
	overrideMap, overrideIsMap := override.(map[string]any)
	baseMap, baseIsMap := base.(map[string]any)
	if !overrideIsMap || !baseIsMap {
		return cloneYAMLValue(override)
	}
	merged := cloneYAMLMap(baseMap)
	for key, value := range overrideMap {
		if current, ok := merged[key]; ok {
			merged[key] = overlayMigrationValues(current, value)
		} else {
			merged[key] = cloneYAMLValue(value)
		}
	}
	return merged
}

var legacyCredentialName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func migrateLegacyDNSCredentials(sources map[string]map[string]any, order []string, secrets map[string]any, key []byte) (bool, error) {
	type candidate struct {
		source string
		path   []string
		fields map[string]string
	}
	type providerAlias struct {
		source string
		path   []string
		value  any
	}
	providerPath := []string{"server", "ssl", "letsencrypt", "dns_provider"}
	aliasPaths := [][]string{
		{"server", "ssl", "dns01", "provider"},
		{"server", "ssl", "letsencrypt", "provider"},
	}
	provider := ""
	canonicalProvider := false
	for _, sourcePath := range order {
		if value, ok := getPath(sources[sourcePath], providerPath); ok {
			canonicalProvider = true
			provider = ""
			if text, ok := value.(string); ok {
				provider = strings.TrimSpace(text)
			}
		}
	}
	if value, ok := getPath(secrets, providerPath); ok {
		canonicalProvider = true
		provider = ""
		if text, ok := value.(string); ok {
			provider = strings.TrimSpace(text)
		}
	}
	var aliases []providerAlias
	for _, sourcePath := range order {
		for _, path := range aliasPaths {
			if value, ok := getPath(sources[sourcePath], path); ok {
				aliases = append(aliases, providerAlias{source: sourcePath, path: path, value: value})
			}
		}
	}
	if !canonicalProvider && len(aliases) > 0 {
		providerValue := aliases[0].value
		for _, alias := range aliases[1:] {
			left, leftIsString := providerValue.(string)
			right, rightIsString := alias.value.(string)
			if leftIsString && rightIsString {
				if strings.TrimSpace(left) != strings.TrimSpace(right) {
					return false, errors.New("legacy DNS provider aliases conflict")
				}
				continue
			}
			if !reflect.DeepEqual(providerValue, alias.value) {
				return false, errors.New("legacy DNS provider aliases conflict")
			}
		}
		text, ok := providerValue.(string)
		if !ok {
			return false, errors.New("legacy DNS provider alias is not a string")
		}
		provider = strings.TrimSpace(text)
	}
	applyProviderAliases := func() bool {
		changed := false
		if !canonicalProvider && len(aliases) > 0 {
			selected := aliases[len(aliases)-1]
			putPath(sources[selected.source], providerPath, provider)
			changed = true
		}
		for _, alias := range aliases {
			if _, removed := takePath(sources[alias.source], alias.path); removed {
				changed = true
			}
		}
		return changed
	}
	var candidates []candidate
	for _, sourcePath := range order {
		for _, path := range [][]string{
			{"server", "ssl", "dns01", "credentials_encrypted"},
			{"server", "ssl", "letsencrypt", "credentials_encrypted"},
		} {
			value, ok := getPath(sources[sourcePath], path)
			if !ok {
				continue
			}
			if provider == "" || len(key) != 32 {
				return false, errors.New("legacy DNS credentials have no provider or encryption key")
			}
			ciphertext, ok := value.(string)
			if !ok || !strings.HasPrefix(ciphertext, "enc:v1:") {
				return false, errors.New("legacy DNS credentials are not valid encrypted values")
			}
			plaintext, err := ssl.DecryptCredential(key, ciphertext)
			if err != nil {
				return false, errors.New("legacy DNS credentials could not be decrypted")
			}
			fields, err := decodeLegacyDNSCredentialFields([]byte(plaintext))
			if err != nil || len(fields) == 0 {
				return false, errors.New("legacy DNS credentials are not a non-empty JSON object of strings")
			}
			for name := range fields {
				if !legacyCredentialName.MatchString(name) {
					return false, errors.New("legacy DNS credential name is not a valid environment variable")
				}
			}
			candidates = append(candidates, candidate{source: sourcePath, path: path, fields: fields})
		}
	}
	if len(candidates) == 0 {
		return applyProviderAliases(), nil
	}
	if provider == "" {
		return false, errors.New("legacy DNS credentials have no provider")
	}
	used := map[string]struct{}{}
	for _, root := range append([]map[string]any{secrets}, orderedMaps(sources, order)...) {
		if raw, ok := getPath(root, []string{"server", "ssl", "letsencrypt", "dns_credentials"}); ok {
			if values, ok := raw.(map[string]any); ok {
				for name := range values {
					used[name] = struct{}{}
				}
			}
		}
	}
	for _, item := range candidates {
		for name := range item.fields {
			if _, exists := used[name]; exists {
				return false, errors.New("legacy DNS credential name collides with an existing credential")
			}
			used[name] = struct{}{}
		}
	}
	encrypted := make([]map[string]any, len(candidates))
	for index, item := range candidates {
		encrypted[index] = make(map[string]any, len(item.fields))
		for name, value := range item.fields {
			ciphertext, err := ssl.EncryptCredential(key, value)
			if err != nil {
				return false, errors.New("legacy DNS credentials could not be re-encrypted")
			}
			encrypted[index][name] = ciphertext
		}
	}
	for index, item := range candidates {
		root := sources[item.source]
		takePath(root, item.path)
		current, _ := getPath(root, []string{"server", "ssl", "letsencrypt", "dns_credentials"})
		credentialMap, _ := current.(map[string]any)
		if credentialMap == nil {
			credentialMap = map[string]any{}
			putPath(root, []string{"server", "ssl", "letsencrypt", "dns_credentials"}, credentialMap)
		}
		mergeMigrationMaps(credentialMap, encrypted[index])
	}
	applyProviderAliases()
	return true, nil
}

func decodeLegacyDNSCredentialFields(data []byte) (map[string]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, errors.New("invalid legacy DNS credential object")
	}
	fields := map[string]string{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid legacy DNS credential name")
		}
		if _, duplicate := fields[name]; duplicate {
			return nil, errors.New("duplicate legacy DNS credential name")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errors.New("invalid legacy DNS credential value")
		}
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || trimmed[0] != '"' {
			return nil, errors.New("legacy DNS credential value is not a string")
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return nil, errors.New("legacy DNS credential value is not a string")
		}
		fields[name] = text
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return nil, errors.New("invalid legacy DNS credential object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing data after legacy DNS credential object")
	}
	return fields, nil
}

func orderedMaps(values map[string]map[string]any, order []string) []map[string]any {
	result := make([]map[string]any, 0, len(order))
	for _, path := range order {
		result = append(result, values[path])
	}
	return result
}

func extractSecrets(source, destination map[string]any) bool {
	changed := false
	for _, path := range configSecretPaths {
		value, ok := takePath(source, path)
		if !ok {
			continue
		}
		if pathEqual(path, []string{"db", "token"}) || pathEqual(path, []string{"server", "cache", "password"}) {
			if !nonEmpty(value) {
				putPath(source, path, value)
				continue
			}
		}
		if pathEqual(path, []string{"db", "url"}) || pathEqual(path, []string{"server", "cache", "url"}) {
			text, ok := value.(string)
			if !ok || !migrationURLHasCredential(text) {
				putPath(source, path, value)
				continue
			}
		}
		if pathEqual(path, []string{"server", "metrics", "auth", "tokens"}) {
			if existing, exists := getPath(destination, path); exists {
				if existingMap, ok := existing.(map[string]any); ok {
					if sourceMap, ok := value.(map[string]any); ok {
						mergeMigrationMaps(existingMap, sourceMap)
					}
				}
				changed = true
				continue
			}
		}
		if existing, exists := getPath(destination, path); !exists || emptyMigrationValue(existing) {
			putPath(destination, path, value)
		}
		changed = true
	}
	// The URL credentials are migrated as a whole URL to preserve driver options.
	for _, path := range [][]string{{"db", "url"}, {"server", "cache", "url"}} {
		value, ok := getPath(source, path)
		if !ok {
			continue
		}
		text, ok := value.(string)
		if !ok || !migrationURLHasCredential(text) {
			continue
		}
		takePath(source, path)
		if existing, exists := getPath(destination, path); !exists || emptyMigrationValue(existing) {
			putPath(destination, path, text)
		}
		changed = true
	}
	if contact, ok := getPath(source, []string{"server", "contact"}); ok {
		if roles, ok := contact.(map[string]any); ok {
			for role, raw := range roles {
				roleMap, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				webhooks, ok := roleMap["webhooks"].(map[string]any)
				if !ok {
					continue
				}
				secretHooks := map[string]any{}
				for key, value := range webhooks {
					if !strings.HasSuffix(key, "_secret") && !nonEmpty(value) {
						continue
					}
					secretHooks[key] = value
					delete(webhooks, key)
				}
				if len(secretHooks) == 0 {
					continue
				}
				path := []string{"server", "contact", role, "webhooks"}
				existing, _ := getPath(destination, path)
				existingMap, _ := existing.(map[string]any)
				if existingMap == nil {
					putPath(destination, path, secretHooks)
				} else {
					mergeMigrationMaps(existingMap, secretHooks)
				}
				changed = true
			}
		}
	}
	return changed
}

func encryptMigratedDNSCredentials(secrets map[string]any, key []byte) (bool, error) {
	value, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials"})
	if !ok {
		return false, nil
	}
	credentials, ok := value.(map[string]any)
	if !ok {
		return false, nil
	}
	changed := false
	for name, raw := range credentials {
		text, ok := raw.(string)
		if !ok || text == "" || strings.HasPrefix(text, "enc:v1:") || strings.HasPrefix(text, "${") {
			continue
		}
		if len(key) != 32 {
			return false, fmt.Errorf("cannot migrate DNS credentials without the 32-byte server.security.encryption_key")
		}
		encrypted, err := ssl.EncryptCredential(key, text)
		if err != nil {
			return false, fmt.Errorf("encrypt DNS credential %s during configuration migration: %w", name, err)
		}
		credentials[name] = encrypted
		changed = true
	}
	return changed, nil
}

func hasPlainDNSCredentials(secrets map[string]any) bool {
	value, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials"})
	if !ok {
		return false
	}
	credentials, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, raw := range credentials {
		text, ok := raw.(string)
		if ok && text != "" && !strings.HasPrefix(text, "enc:v1:") && !strings.HasPrefix(text, "${") {
			return true
		}
	}
	return false
}

func takePath(root map[string]any, path []string) (any, bool) {
	if len(path) == 0 {
		return nil, false
	}
	parent := root
	for _, key := range path[:len(path)-1] {
		next, ok := parent[key].(map[string]any)
		if !ok {
			return nil, false
		}
		parent = next
	}
	value, ok := parent[path[len(path)-1]]
	if ok {
		delete(parent, path[len(path)-1])
	}
	return value, ok
}

func getPath(root map[string]any, path []string) (any, bool) {
	current := any(root)
	for _, key := range path {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = mapping[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func putPath(root map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	current := root
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[key] = next
		}
		current = next
	}
	last := path[len(path)-1]
	if _, exists := current[last]; !exists {
		current[last] = value
	}
}

func putLegacyPath(root map[string]any, path []string, value any) {
	if existing, ok := getPath(root, path); ok {
		oldMap, oldIsMap := value.(map[string]any)
		newMap, newIsMap := existing.(map[string]any)
		if oldIsMap && newIsMap {
			mergeMigrationMaps(newMap, oldMap)
		}
		return
	}
	putPath(root, path, value)
}

func putReplacementPath(root map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	current := root
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func mergeMigrationMaps(destination, preferred map[string]any) {
	for key, value := range preferred {
		if nested, ok := value.(map[string]any); ok {
			current, isMap := destination[key].(map[string]any)
			if !isMap {
				current = map[string]any{}
				destination[key] = current
			}
			mergeMigrationMaps(current, nested)
		} else if _, exists := destination[key]; !exists {
			destination[key] = value
		}
	}
}

func readMigrationMap(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := rejectDuplicateYAMLKeys(data); err != nil {
		return nil, err
	}
	return decodeYAMLMap(data)
}

func rejectDuplicateYAMLKeys(data []byte) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	var walk func(*yaml.Node) error
	walk = func(node *yaml.Node) error {
		if node.Kind == yaml.MappingNode {
			seen := map[string]bool{}
			for index := 0; index+1 < len(node.Content); index += 2 {
				key := node.Content[index].Value
				if seen[key] {
					return fmt.Errorf("duplicate key %q", key)
				}
				seen[key] = true
				if err := walk(node.Content[index+1]); err != nil {
					return err
				}
			}
		} else {
			for _, child := range node.Content {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, child := range document.Content {
		if err := walk(child); err != nil {
			return err
		}
	}
	return nil
}

func migrationWritable(configDir, serverPath, secretsPath string) bool {
	for _, path := range []string{configDir, serverPath} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0o200 == 0 {
			return false
		}
	}
	for _, path := range []string{secretsPath} {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o200 == 0 {
			return false
		}
	}
	return true
}

func writeMigrationBackup(path string, data []byte) error {
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return err
	}
	directory := filepath.Dir(target)
	tmp, err := os.CreateTemp(directory, ".server-yml-backup-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	backupPath := target + ".bak"
	if err := os.Remove(backupPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		return err
	}
	if err := os.Chmod(backupPath, 0o600); err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if runtime.GOOS == "windows" {
		return nil
	}
	return dir.Sync()
}

func ensureMigrationBackup(path string, data []byte) (bool, error) {
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return false, err
	}
	backupPath := target + ".bak"
	info, err := os.Lstat(backupPath)
	if err == nil {
		if info.Mode().IsRegular() && info.Mode().Perm() == 0o600 {
			existing, readErr := os.ReadFile(backupPath)
			if readErr == nil && string(existing) == string(data) {
				return false, nil
			}
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := writeMigrationBackup(path, data); err != nil {
		return false, err
	}
	return true, nil
}

func marshalMigration(value any) []byte {
	data, err := yaml.Marshal(value)
	if err != nil {
		return []byte("{}\n")
	}
	return data
}

func migrationYAMLWithChanges(original []byte, updated map[string]any) ([]byte, error) {
	if len(original) == 0 {
		return marshalMigration(updated), nil
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("configuration document is not a YAML mapping")
	}
	originalValues, err := decodeYAMLMap(original)
	if err != nil {
		return nil, err
	}
	if err := updateMigrationYAMLMapping(document.Content[0], originalValues, updated); err != nil {
		return nil, err
	}
	return yaml.Marshal(&document)
}

func updateMigrationYAMLMapping(node *yaml.Node, original, updated map[string]any) error {
	seen := make(map[string]bool, len(node.Content)/2)
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		oldValue, oldExists := original[key]
		newValue, newExists := updated[key]
		if !newExists {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		seen[key] = true
		oldMap, oldIsMap := oldValue.(map[string]any)
		newMap, newIsMap := newValue.(map[string]any)
		if oldExists && oldIsMap && newIsMap && valueNode.Kind == yaml.MappingNode {
			if err := updateMigrationYAMLMapping(valueNode, oldMap, newMap); err != nil {
				return err
			}
		} else if !oldExists || !reflect.DeepEqual(oldValue, newValue) {
			replacement, err := migrationYAMLNode(newValue)
			if err != nil {
				return err
			}
			replacement.HeadComment = valueNode.HeadComment
			replacement.LineComment = valueNode.LineComment
			replacement.FootComment = valueNode.FootComment
			node.Content[index+1] = replacement
		}
		index += 2
	}
	keys := make([]string, 0, len(updated))
	for key := range updated {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		keyNode, err := migrationYAMLNode(key)
		if err != nil {
			return err
		}
		valueNode, err := migrationYAMLNode(updated[key])
		if err != nil {
			return err
		}
		node.Content = append(node.Content, keyNode, valueNode)
	}
	return nil
}

func migrationYAMLNode(value any) (*yaml.Node, error) {
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("could not encode migrated YAML value")
	}
	return document.Content[0], nil
}

func mustDecodeYAMLMap(data []byte) map[string]any { values, _ := decodeYAMLMap(data); return values }

func yamlMapsEqual(left, right map[string]any) bool {
	leftData, _ := yaml.Marshal(left)
	rightData, _ := yaml.Marshal(right)
	return bytes.Equal(leftData, rightData)
}

func migrationURLHasCredential(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	if parsed.User != nil {
		return true
	}
	for key, values := range parsed.Query() {
		if strings.EqualFold(key, "password") || strings.EqualFold(key, "pwd") || strings.EqualFold(key, "token") || strings.EqualFold(key, "authToken") {
			for _, item := range values {
				if item != "" {
					return true
				}
			}
		}
	}
	return false
}

func integerValue(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case uint64:
		return int(number), true
	case string:
		var parsed int
		_, err := fmt.Sscanf(number, "%d", &parsed)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func taskMatchesDefault(task map[string]any, enabled bool, schedule string) bool {
	if value, exists := task["timeout"]; exists {
		text, ok := value.(string)
		if !ok || text != "1h" {
			return false
		}
	}
	if value, exists := task["enabled"]; exists {
		boolean, ok := value.(bool)
		if !ok || boolean != enabled {
			return false
		}
	}
	if value, exists := task["schedule"]; exists {
		text, ok := value.(string)
		if !ok || text != schedule {
			return false
		}
	}
	if value, exists := task["retry_on_fail"]; exists {
		boolean, ok := value.(bool)
		if !ok || boolean {
			return false
		}
	}
	if value, exists := task["retry_delay"]; exists {
		if number, ok := integerValue(value); !ok || number != 0 {
			return false
		}
	}
	return true
}

func nonEmpty(value any) bool { return value != nil && value != "" }

func emptyMigrationValue(value any) bool {
	if value == nil {
		return true
	}
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text) == ""
	}
	return false
}

func pathEqual(left, right []string) bool { return strings.Join(left, ".") == strings.Join(right, ".") }

func migrationReadOnly(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		log.Printf("Warning: configuration migration skipped: configuration paths are read-only")
		return nil
	}
	return err
}

func writeMigrationAtomic(path string, data []byte) error {
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return err
	}
	directory := filepath.Dir(target)
	if err := os.Chmod(directory, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(directory, ".config-migration-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	if err := os.Chmod(target, 0o600); err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if runtime.GOOS == "windows" {
		return nil
	}
	return dir.Sync()
}
