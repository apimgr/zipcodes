package config

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/ssl"
	"gopkg.in/yaml.v3"
)

func TestMigrateConfigurationPreservesFilesAndSecretPrecedence(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	server := `server:
  port: 8080
  token: old-token
  database:
    driver: sqlite
    url: libsql://db.example.test?authToken=db-secret
  seo:
    default_title: Legacy title
  pages:
    about:
      content: About text
  notifications:
    email:
      smtp:
        password: smtp-secret
  logs:
    remote:
      loki:
        auth:
          bearer_token: loki-bearer-secret
          username: loki-user-secret
          password: loki-password-secret
web:
  ui:
    theme: dark
project:
  feature: enabled
`
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "branding.yml"), []byte("server:\n  branding:\n    title: Operator title\nweb:\n  ui:\n    theme: light\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "security.yml"), []byte("web:\n  security:\n    policy: Migrated disclosure policy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets.yml"), []byte("server:\n  token: existing-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := MigrateConfiguration(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("migration reported no changes")
	}
	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != server {
		t.Fatal("backup does not contain the original server.yml")
	}

	readYAML := func(path string) map[string]any {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err := yaml.Unmarshal(data, &values); err != nil {
			t.Fatal(err)
		}
		return values
	}
	main := readYAML(serverPath)
	if got, exists := nestedValue(main, "server", "branding", "content", "about", "body"); !exists || got != "About text" {
		t.Fatalf("legacy page content = %v, exists=%t; want in-place canonical branding content", got, exists)
	}
	if _, exists := nestedValue(main, "server", "token"); exists {
		t.Fatal("server token remained in server.yml")
	}
	if _, exists := nestedValue(main, "server", "database", "url"); exists {
		t.Fatal("credential-bearing database URL remained in server.yml")
	}
	if got, ok := nestedValue(main, "server", "port"); !ok || got != 8080 {
		t.Fatalf("server port = %v, want 8080", got)
	}
	if got, ok := nestedValue(main, "web", "ui", "theme"); !ok || got != "dark" {
		t.Fatalf("ordinary web.ui value = %v, want retained base value", got)
	}
	branding := readYAML(filepath.Join(dropinDir, "branding.yml"))
	if got, ok := nestedValue(branding, "web", "ui", "theme"); !ok || got != "light" {
		t.Fatalf("branding drop-in precedence was not preserved for theme: %#v", branding)
	}
	security := readYAML(filepath.Join(dropinDir, "security.yml"))
	if got, ok := nestedValue(security, "web", "security", "policy"); !ok || got != "Migrated disclosure policy" {
		t.Fatalf("noncanonical web drop-in was changed: %#v", security)
	}
	if got, ok := nestedValue(branding, "server", "branding", "title"); !ok || got != "Operator title" {
		t.Fatalf("branding title = %v, want existing operator title", got)
	}
	if got, ok := nestedValue(branding, "web", "ui", "theme"); !ok || got != "light" {
		t.Fatalf("web.ui.theme = %v, want light", got)
	}
	if got, ok := nestedValue(branding, "server", "branding", "title"); !ok || got != "Operator title" {
		t.Fatalf("legacy title overwrote existing title: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dropinDir, "app.yml")); !os.IsNotExist(err) {
		t.Fatal("migration created an application drop-in")
	}
	secrets := readYAML(filepath.Join(root, "secrets.yml"))
	if got, ok := nestedValue(secrets, "server", "token"); !ok || got != "existing-token" {
		t.Fatalf("existing secret = %v, want existing-token", got)
	}
	if got, ok := nestedValue(secrets, "server", "notifications", "email", "smtp", "password"); !ok || got != "smtp-secret" {
		t.Fatalf("SMTP password = %v, want migrated secret", got)
	}
	if got, ok := nestedValue(secrets, "server", "database", "url"); !ok || got != "libsql://db.example.test?authToken=db-secret" {
		t.Fatalf("database URL = %v, want migrated URL", got)
	}
	for key, expected := range map[string]string{"bearer_token": "loki-bearer-secret", "username": "loki-user-secret", "password": "loki-password-secret"} {
		if got, ok := nestedValue(secrets, "server", "logs", "remote", "loki", "auth", key); !ok || got != expected {
			t.Errorf("Loki %s = %v, want migrated secret", key, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dropinDir, "notifications.yml")); !os.IsNotExist(err) {
		t.Fatal("migration created an area drop-in")
	}
	changed, err = MigrateConfiguration(serverPath)
	if err != nil || changed {
		t.Fatalf("second migration = (%v, %v), want idempotent (false, nil)", changed, err)
	}
}

func TestMigrateConfigurationSkipsInvalidAndReadOnlyFiles(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	invalid := []byte("server: [broken\n")
	if err := os.WriteFile(serverPath, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := MigrateConfiguration(serverPath)
	if err != nil || changed {
		t.Fatalf("invalid configuration migration = (%v, %v), want (false, nil)", changed, err)
	}
	if _, err := os.Stat(serverPath + ".bak"); !os.IsNotExist(err) {
		t.Fatal("invalid configuration was backed up or changed")
	}

	valid := []byte("server:\n  pages:\n    about:\n      enabled: true\n")
	if err := os.WriteFile(serverPath, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(root, 0o700); err != nil {
			t.Errorf("restore migration test directory permissions: %v", err)
		}
	}()
	changed, err = MigrateConfiguration(serverPath)
	if err != nil || changed {
		t.Fatalf("read-only migration = (%v, %v), want (false, nil)", changed, err)
	}
	data, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(valid) {
		t.Fatal("read-only configuration was modified")
	}
}

func TestMigrateConfigurationUsesMergedDropInSecretPrecedence(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("server:\n  token: server-token\nproject:\n  feature: server-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"10-first.yml": "first-token", "20-last.yml": "last-token"} {
		data := []byte("server:\n  token: " + value + "\n")
		if err := os.WriteFile(filepath.Join(dropinDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "30-app.yml"), []byte("project:\n  feature: drop-in-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := MigrateConfiguration(serverPath); err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed", changed, err)
	}
	secrets, err := readMigrationMap(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := getPath(secrets, []string{"server", "token"}); !ok || got != "last-token" {
		t.Fatalf("migrated token = %v, want last byte-sorted drop-in value", got)
	}
	server, err := readMigrationMap(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(server, []string{"server", "token"}); exists {
		t.Fatal("server.yml retained a secret after writing secrets.yml")
	}
	if got, exists := getPath(server, []string{"project", "feature"}); !exists || got != "server-value" {
		t.Fatalf("unknown setting moved from server.yml: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dropinDir, "app.yml")); !os.IsNotExist(err) {
		t.Fatal("migration created an application drop-in")
	}
	for _, name := range []string{"10-first.yml", "20-last.yml"} {
		values, err := readMigrationMap(filepath.Join(dropinDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := getPath(values, []string{"server", "token"}); exists {
			t.Fatalf("drop-in %s retained a secret after writing secrets.yml", name)
		}
	}
}

func TestMigrateConfigurationMovesWebhookTransportURLsIntoSecrets(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	contactPath := filepath.Join(dropinDir, "contact.yml")
	if err := os.WriteFile(contactPath, []byte("server:\n  contact:\n    general:\n      webhooks:\n        generic: https://hooks.example.test/zipcodes\n        generic_secret: configured-webhook-secret\n        discord: ''\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if changed, err := MigrateConfiguration(serverPath); err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed", changed, err)
	}
	secrets, err := readMigrationMap(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"server.contact.general.webhooks.generic":        "https://hooks.example.test/zipcodes",
		"server.contact.general.webhooks.generic_secret": "configured-webhook-secret",
	} {
		if got, ok := getPath(secrets, strings.Split(path, ".")); !ok || got != want {
			t.Errorf("migrated %s = %#v, want %q", path, got, want)
		}
	}
	if _, exists := getPath(secrets, []string{"server", "contact", "general", "webhooks", "discord"}); exists {
		t.Fatal("empty webhook URL default was moved into secrets.yml")
	}
	contact, err := readMigrationMap(contactPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(contact, []string{"server", "contact", "general", "webhooks", "generic"}); exists {
		t.Fatal("webhook URL remained in the contact area file")
	}
	if _, exists := getPath(contact, []string{"server", "contact", "general", "webhooks", "generic_secret"}); exists {
		t.Fatal("webhook secret remained in the contact area file")
	}
	if got, exists := getPath(contact, []string{"server", "contact", "general", "webhooks", "discord"}); !exists || got != "" {
		t.Fatalf("empty webhook URL default = %#v, exists=%t; want it retained in contact.yml", got, exists)
	}
}

func TestMigrateWebhookSecretsUseHighestPrecedenceSource(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	webhook := func(url, secret string) string {
		return "server:\n  port: 8080\n  contact:\n    general:\n      webhooks:\n        generic: " + url + "\n        generic_secret: " + secret + "\n"
	}
	if err := os.WriteFile(serverPath, []byte(webhook("https://server.example.test/hook", "server-secret")), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"10-contact.yml": webhook("https://dropin.example.test/hook", "dropin-secret"),
		"20-contact.yml": webhook("https://later.example.test/hook", "later-secret"),
	} {
		if err := os.WriteFile(filepath.Join(dropinDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secretsPath := filepath.Join(root, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte("server:\n  contact:\n    general:\n      webhooks:\n        generic: https://secrets.example.test/hook\n        generic_secret: secrets-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if changed, err := MigrateConfiguration(serverPath); err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed", changed, err)
	}
	secrets, err := readMigrationMap(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"server.contact.general.webhooks.generic":        "https://secrets.example.test/hook",
		"server.contact.general.webhooks.generic_secret": "secrets-secret",
	} {
		if got, ok := getPath(secrets, strings.Split(path, ".")); !ok || got != want {
			t.Errorf("effective secret %s = %#v, want %q", path, got, want)
		}
	}
	for _, source := range []string{serverPath, filepath.Join(dropinDir, "10-contact.yml"), filepath.Join(dropinDir, "20-contact.yml")} {
		values, err := readMigrationMap(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"generic", "generic_secret"} {
			if _, exists := getPath(values, []string{"server", "contact", "general", "webhooks", key}); exists {
				t.Errorf("%s retained duplicate webhook key %s", source, key)
			}
		}
	}
	loaded, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Server.Contact.General.Webhooks["generic"]; got != "https://secrets.example.test/hook" {
		t.Fatalf("effective runtime webhook URL = %q", got)
	}
	if got := loaded.Secrets.Server.Contact.General.Webhooks["generic_secret"]; got != "secrets-secret" {
		t.Fatalf("effective runtime webhook secret = %q", got)
	}
}

func TestMigrateLegacyConfigurationMappings(t *testing.T) {
	values, err := decodeYAMLMap([]byte(`server:
  port: 8080
  https_port: 8443
  ssl:
    enabled: false
  logging:
    access_format: common
    level: info
  web:
    cookie_consent:
      message: Consent
      policy_url: /privacy
      enabled: false
  security_headers:
    hsts: true
    hsts_max_age: 31536000
  seo:
    default_title: Legacy
    opengraph:
      image: /old.png
  branding:
    title: ''
  scheduler:
    tasks:
      backup_daily:
        enabled: true
        schedule: '0 2 * * *'
        retention: 5
      update_check:
        enabled: false
        schedule: '0 7 * * *'
        timeout: 30m
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyKeys(values); err != nil {
		t.Fatal(err)
	}
	if got, ok := nestedValue(values, "server", "port"); !ok || got != "8080,8443" {
		t.Fatalf("dual port = %v, want quoted dual port", got)
	}
	if got, ok := nestedValue(values, "server", "ssl", "enabled"); !ok || got != false {
		t.Fatalf("SSL enabled = %v, want unchanged false", got)
	}
	if got, ok := nestedValue(values, "server", "logs", "access", "format"); !ok || got != "common" {
		t.Fatalf("legacy access format = %v", got)
	}
	if got, ok := nestedValue(values, "server", "privacy", "consent", "message"); !ok || got != "Consent" {
		t.Fatalf("consent message = %v", got)
	}
	if got, ok := nestedValue(values, "web", "hsts", "max_age_seconds"); !ok || got != 31536000 {
		t.Fatalf("HSTS max age = %v", got)
	}
	if got, ok := nestedValue(values, "server", "branding", "title"); !ok || got != "Legacy" {
		t.Fatalf("empty canonical title did not accept legacy title: %v", got)
	}
	if _, ok := nestedValue(values, "server", "seo", "opengraph", "image"); ok {
		t.Fatal("legacy OpenGraph image remained")
	}
	if _, ok := nestedValue(values, "server", "scheduler", "tasks", "backup_daily"); ok {
		t.Fatal("default built-in task was not omitted")
	}
	if _, ok := nestedValue(values, "server", "scheduler", "tasks", "backup_daily", "retention"); ok {
		t.Fatal("unsupported scheduler task key remained")
	}
	if _, ok := nestedValue(values, "server", "scheduler", "tasks", "update_check", "retention"); ok {
		t.Fatal("unsupported task key remained")
	}
	if got, ok := nestedValue(values, "server", "scheduler", "tasks", "update_check", "timeout"); !ok || got != "30m" {
		t.Fatalf("supported scheduler timeout = %v, want 30m", got)
	}
}

func TestLegacyKeyTableMappingsPreserveValues(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantPath  []string
		wantValue any
		wantExtra map[string]any
		removed   [][]string
	}{
		{name: "server web", input: "server:\n  web:\n    ui:\n      theme: dark\n", wantPath: []string{"web", "ui", "theme"}, wantValue: "dark"},
		{name: "server logging level", input: "server:\n  logging:\n    level: debug\n", wantPath: []string{"server", "logs", "level"}, wantValue: "debug"},
		{name: "server logging access format", input: "server:\n  logging:\n    access_format: common\n", wantPath: []string{"server", "logs", "access", "format"}, wantValue: "common"},
		{name: "server cookie consent message", input: "server:\n  web:\n    cookie_consent:\n      message: Legacy consent\n", wantPath: []string{"server", "privacy", "consent", "message"}, wantValue: "Legacy consent"},
		{name: "server cookie consent policy", input: "server:\n  web:\n    cookie_consent:\n      policy_url: /legacy-policy\n", wantPath: []string{"server", "privacy", "consent", "policy", "url"}, wantValue: "/legacy-policy"},
		{name: "legacy security header HSTS", input: "server:\n  security_headers:\n    hsts: false\n", wantPath: []string{"web", "hsts", "enabled"}, wantValue: false},
		{name: "legacy security header HSTS max age", input: "server:\n  security_headers:\n    hsts_max_age: 86400\n", wantPath: []string{"web", "hsts", "max_age_seconds"}, wantValue: 86400},
		{name: "HSTS", input: "server:\n  security:\n    hsts:\n      enabled: true\n", wantPath: []string{"web", "hsts", "enabled"}, wantValue: true},
		{name: "NEL", input: "server:\n  security:\n    nel:\n      enabled: true\n", wantPath: []string{"web", "headers", "nel", "enabled"}, wantValue: true},
		{name: "clear site data", input: "server:\n  security:\n    headers:\n      clear_site_data:\n        enabled: true\n", wantPath: []string{"web", "headers", "clear_site_data", "enabled"}, wantValue: true},
		{name: "server CSRF", input: "server:\n  security:\n    csrf:\n      enabled: true\n", wantPath: []string{"server", "csrf", "enabled"}, wantValue: true},
		{name: "web CSRF", input: "web:\n  csrf:\n    enabled: true\n", wantPath: []string{"server", "csrf", "enabled"}, wantValue: true},
		{name: "database primary", input: "database:\n  type: legacy\n  primary:\n    driver: sqlite\n    url: local.db\n", wantPath: []string{"server", "database", "driver"}, wantValue: "sqlite", removed: [][]string{{"database"}}},
		{name: "database type", input: "database:\n  type: sqlite\n", wantPath: []string{"server", "database", "driver"}, wantValue: "sqlite"},
		{name: "canonical database driver wins", input: "database:\n  type: legacy\n  driver: postgres\n", wantPath: []string{"server", "database", "driver"}, wantValue: "postgres"},
		{name: "server title", input: "server:\n  title: Legacy\n", wantPath: []string{"server", "branding", "title"}, wantValue: "Legacy"},
		{name: "canonical server title wins", input: "server:\n  title: Legacy\n  branding:\n    title: Canonical\n", wantPath: []string{"server", "branding", "title"}, wantValue: "Canonical", removed: [][]string{{"server", "title"}}},
		{name: "server description", input: "server:\n  description: Legacy\n", wantPath: []string{"server", "branding", "description"}, wantValue: "Legacy"},
		{name: "default title", input: "server:\n  seo:\n    default_title: Legacy\n", wantPath: []string{"server", "branding", "title"}, wantValue: "Legacy"},
		{name: "default description", input: "server:\n  seo:\n    default_description: Legacy\n", wantPath: []string{"server", "branding", "description"}, wantValue: "Legacy"},
		{name: "OpenGraph image", input: "server:\n  seo:\n    opengraph:\n      image: /legacy.png\n", wantPath: []string{"server", "seo", "og_image"}, wantValue: "/legacy.png"},
		{name: "canonical OpenGraph image wins", input: "server:\n  seo:\n    og_image: /canonical.png\n    opengraph:\n      image: /legacy.png\n", wantPath: []string{"server", "seo", "og_image"}, wantValue: "/canonical.png", removed: [][]string{{"server", "seo", "opengraph", "image"}}},
		{name: "OpenGraph description removal", input: "server:\n  seo:\n    opengraph:\n      description: Legacy\n", removed: [][]string{{"server", "seo", "opengraph", "description"}}},
		{name: "Twitter site", input: "server:\n  seo:\n    twitter:\n      site: '@legacy'\n", wantPath: []string{"server", "seo", "twitter_handle"}, wantValue: "@legacy"},
		{name: "canonical Twitter handle wins", input: "server:\n  seo:\n    twitter_handle: '@canonical'\n    twitter:\n      site: '@legacy'\n", wantPath: []string{"server", "seo", "twitter_handle"}, wantValue: "@canonical", removed: [][]string{{"server", "seo", "twitter", "site"}}},
		{name: "branding favicon URL", input: "server:\n  branding:\n    favicon_url: /legacy.ico\n", wantPath: []string{"server", "branding", "favicon"}, wantValue: "/legacy.ico"},
		{name: "logo URL", input: "server:\n  branding:\n    logo_url: /legacy.svg\n", wantPath: []string{"server", "branding", "logo"}, wantValue: "/legacy.svg"},
		{name: "favicon URL", input: "web:\n  favicon_url: /legacy.ico\n", wantPath: []string{"server", "branding", "favicon"}, wantValue: "/legacy.ico"},
		{name: "UI favicon", input: "web:\n  ui:\n    favicon: /legacy.ico\n", wantPath: []string{"server", "branding", "favicon"}, wantValue: "/legacy.ico"},
		{name: "UI logo", input: "web:\n  ui:\n    logo: /legacy.svg\n", wantPath: []string{"server", "branding", "logo"}, wantValue: "/legacy.svg"},
		{name: "primary color", input: "server:\n  branding:\n    primary_color: '#123456'\n", wantPath: []string{"web", "ui", "accent"}, wantValue: "#123456"},
		{name: "escaped footer text", input: "server:\n  branding:\n    footer_text: '<unsafe>'\n", wantPath: []string{"server", "branding", "content", "footer", "body"}, wantValue: "<p>&lt;unsafe&gt;</p>", wantExtra: map[string]any{"server.branding.content.footer.format": "html"}},
		{name: "HTML footer", input: "web:\n  footer:\n    custom_html: '<p>kept</p>'\n", wantPath: []string{"server", "branding", "content", "footer", "body"}, wantValue: "<p>kept</p>", wantExtra: map[string]any{"server.branding.content.footer.format": "html"}},
		{name: "page content", input: "server:\n  pages:\n    privacy:\n      content: 'Legacy policy'\n", wantPath: []string{"server", "branding", "content", "privacy", "body"}, wantValue: "Legacy policy", wantExtra: map[string]any{"server.branding.content.privacy.format": "md"}},
		{name: "about page content", input: "server:\n  pages:\n    about:\n      content: 'Legacy about'\n", wantPath: []string{"server", "branding", "content", "about", "body"}, wantValue: "Legacy about", wantExtra: map[string]any{"server.branding.content.about.format": "md"}},
		{name: "terms page content", input: "server:\n  pages:\n    terms:\n      content: 'Legacy terms'\n", wantPath: []string{"server", "branding", "content", "terms", "body"}, wantValue: "Legacy terms", wantExtra: map[string]any{"server.branding.content.terms.format": "md"}},
		{name: "admin email", input: "server:\n  admin:\n    email: admin@example.test\n", wantPath: []string{"server", "contact", "admin", "email"}, wantValue: "admin@example.test"},
		{name: "https port", input: "server:\n  port: 8080\n  https_port: 8443\n", wantPath: []string{"server", "port"}, wantValue: "8080,8443", removed: [][]string{{"server", "https_port"}}},
		{name: "https port does not replace an existing dual port", input: "server:\n  port: '8080,8443'\n  https_port: 9443\n", wantPath: []string{"server", "port"}, wantValue: "8080,8443", removed: [][]string{{"server", "https_port"}}},
		{name: "https port without a valid single HTTP port is removed", input: "server:\n  https_port: 8443\n", removed: [][]string{{"server", "https_port"}}},
		{name: "zero HTTPS port is removed", input: "server:\n  port: 8080\n  https_port: 0\n", wantPath: []string{"server", "port"}, wantValue: 8080, removed: [][]string{{"server", "https_port"}}},
		{name: "removed setting", input: "server:\n  admin:\n    path: /admin\n", removed: [][]string{{"server", "admin", "path"}}},
		{name: "removed legacy settings", input: "web:\n  llms:\n    enabled: false\n  permissions_policy: legacy\n  honor_dnt: true\n  robots:\n    ai_bots: false\nserver:\n  privacy:\n    content:\n      enabled: true\n  rate_limit:\n    enabled: true\n    requests: 3\n    window: 1m\n  scheduler:\n    enabled: true\n  maintenance_mode: true\n  mcp:\n    enabled: true\n  i18n:\n    auto_detect: true\n    rtl_languages: [ar]\n    show_selector: true\n    translations_dir: /tmp/translations\n  geoip:\n    enabled: false\n    dir: /old/geoip\n    databases: [legacy]\n    country_mode: all\n  database:\n    sqlite:\n      path: legacy.db\n  metrics:\n    endpoint: /legacy-metrics\n  notifications:\n    email_enabled: true\n    webhook_enabled: true\n  secret_key: legacy\n", removed: [][]string{{"web", "llms", "enabled"}, {"web", "permissions_policy"}, {"web", "honor_dnt"}, {"web", "robots", "ai_bots"}, {"server", "privacy", "content"}, {"server", "rate_limit", "enabled"}, {"server", "rate_limit", "requests"}, {"server", "rate_limit", "window"}, {"server", "scheduler", "enabled"}, {"server", "maintenance_mode"}, {"server", "mcp"}, {"server", "i18n", "auto_detect"}, {"server", "i18n", "rtl_languages"}, {"server", "i18n", "show_selector"}, {"server", "i18n", "translations_dir"}, {"server", "geoip", "enabled"}, {"server", "geoip", "dir"}, {"server", "geoip", "databases"}, {"server", "geoip", "country_mode"}, {"server", "database", "sqlite"}, {"server", "metrics", "endpoint"}, {"server", "notifications", "email_enabled"}, {"server", "notifications", "webhook_enabled"}, {"server", "secret_key"}}},
		{name: "removed SEO toggles", input: "server:\n  seo:\n    enabled: false\n    sitemap:\n      enabled: false\n    feed:\n      enabled: false\n", removed: [][]string{{"server", "seo", "enabled"}, {"server", "seo", "sitemap", "enabled"}, {"server", "seo", "feed", "enabled"}}},
		{name: "removed branding metadata", input: "server:\n  branding:\n    theme_color: '#123456'\n    source_code_url: https://example.test/source\n", removed: [][]string{{"server", "branding", "theme_color"}, {"server", "branding", "source_code_url"}}},
		{name: "removed admin credentials", input: "server:\n  admin:\n    password: legacy\n    token: legacy\n    username: legacy\n    two_factor:\n      enabled: true\n", removed: [][]string{{"server", "admin", "password"}, {"server", "admin", "token"}, {"server", "admin", "username"}, {"server", "admin", "two_factor"}}},
		{name: "removed fixed security headers", input: "server:\n  security_headers:\n    x_frame_options: DENY\n", removed: [][]string{{"server", "security_headers", "x_frame_options"}}},
		{name: "removed non-Clear-Site-Data security headers", input: "server:\n  security:\n    headers:\n      referrer_policy: legacy\n", removed: [][]string{{"server", "security", "headers", "referrer_policy"}}},
		{name: "removed certificate state keeps configured domains", input: "server:\n  ssl:\n    letsencrypt:\n      validated_at: today\n      domain: legacy.example.test\n      domains: [api.example.test, www.example.test]\n", wantPath: []string{"server", "ssl", "letsencrypt", "domains"}, wantValue: []any{"api.example.test", "www.example.test"}, removed: [][]string{{"server", "ssl", "letsencrypt", "validated_at"}, {"server", "ssl", "letsencrypt", "domain"}}},
		{name: "removed cookie consent enable flags", input: "server:\n  web:\n    cookie_consent:\n      enabled: false\nweb:\n  cookie_consent:\n    enabled: false\n", removed: [][]string{{"server", "web", "cookie_consent", "enabled"}, {"web", "cookie_consent", "enabled"}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values, err := decodeYAMLMap([]byte(test.input))
			if err != nil {
				t.Fatal(err)
			}
			if err := migrateLegacyKeys(values); err != nil {
				t.Fatal(err)
			}
			if test.wantPath != nil {
				got, ok := getPath(values, test.wantPath)
				if !ok || !reflect.DeepEqual(got, test.wantValue) {
					t.Fatalf("migrated %v = %#v, want %#v", test.wantPath, got, test.wantValue)
				}
			}
			for dottedPath, expected := range test.wantExtra {
				got, ok := getPath(values, strings.Split(dottedPath, "."))
				if !ok || !reflect.DeepEqual(got, expected) {
					t.Errorf("migrated %s = %#v, want %#v", dottedPath, got, expected)
				}
			}
			for _, path := range test.removed {
				if _, ok := getPath(values, path); ok {
					t.Errorf("legacy path %v remains", path)
				}
			}
		})
	}
}

func TestLegacyLoggingMovesPerKindFieldsWithoutChangingValues(t *testing.T) {
	input := []byte("server:\n  logging:\n    level: debug\n    access_format: custom\n    defaults:\n      rotate: daily\n      keep: 8\n    api:\n      filename: api.log\n      format: json\n      rotate: weekly\n      keep: 4\n")
	values, err := decodeYAMLMap(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyKeys(values); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"server.logs.level":           "debug",
		"server.logs.access.format":   "custom",
		"server.logs.defaults.rotate": "daily",
		"server.logs.defaults.keep":   8,
		"server.logs.api.filename":    "api.log",
		"server.logs.api.format":      "json",
		"server.logs.api.rotate":      "weekly",
		"server.logs.api.keep":        4,
	}
	for dottedPath, expected := range want {
		path := strings.Split(dottedPath, ".")
		got, ok := getPath(values, path)
		if !ok || !reflect.DeepEqual(got, expected) {
			t.Errorf("migrated %s = %#v, want %#v", dottedPath, got, expected)
		}
	}
	if _, ok := getPath(values, []string{"server", "logging"}); ok {
		t.Fatal("legacy server.logging section remains")
	}
}

func TestLegacyMigrationPreservesCanonicalDropInValues(t *testing.T) {
	tests := []struct {
		name       string
		legacyYAML string
		legacyPath []string
		canonical  []string
	}{
		{
			name:       "logging level",
			legacyYAML: "server:\n  logging:\n    level: debug\n",
			legacyPath: []string{"server", "logging", "level"},
			canonical:  []string{"server", "logs", "level"},
		},
		{
			name:       "legacy access log format",
			legacyYAML: "server:\n  logging:\n    access_format: common\n",
			legacyPath: []string{"server", "logging", "access_format"},
			canonical:  []string{"server", "logs", "access", "format"},
		},
		{
			name:       "generic server web setting",
			legacyYAML: "server:\n  web:\n    ui:\n      theme: dark\n",
			legacyPath: []string{"server", "web", "ui", "theme"},
			canonical:  []string{"web", "ui", "theme"},
		},
		{
			name:       "server title",
			legacyYAML: "server:\n  title: Legacy title\n",
			legacyPath: []string{"server", "title"},
			canonical:  []string{"server", "branding", "title"},
		},
		{
			name:       "server description",
			legacyYAML: "server:\n  description: Legacy description\n",
			legacyPath: []string{"server", "description"},
			canonical:  []string{"server", "branding", "description"},
		},
		{
			name:       "SEO title fallback",
			legacyYAML: "server:\n  seo:\n    default_title: Legacy title\n",
			legacyPath: []string{"server", "seo", "default_title"},
			canonical:  []string{"server", "branding", "title"},
		},
		{
			name:       "database driver",
			legacyYAML: "database:\n  type: sqlite\n",
			legacyPath: []string{"database", "type"},
			canonical:  []string{"server", "database", "driver"},
		},
		{
			name:       "CSRF setting",
			legacyYAML: "web:\n  csrf:\n    enabled: true\n",
			legacyPath: []string{"web", "csrf", "enabled"},
			canonical:  []string{"server", "csrf", "enabled"},
		},
		{
			name:       "security CSRF setting",
			legacyYAML: "server:\n  security:\n    csrf:\n      enabled: true\n",
			legacyPath: []string{"server", "security", "csrf", "enabled"},
			canonical:  []string{"server", "csrf", "enabled"},
		},
		{
			name:       "branding accent",
			legacyYAML: "server:\n  branding:\n    primary_color: '#123456'\n",
			legacyPath: []string{"server", "branding", "primary_color"},
			canonical:  []string{"web", "ui", "accent"},
		},
		{
			name:       "branding favicon URL",
			legacyYAML: "server:\n  branding:\n    favicon_url: /legacy.ico\n",
			legacyPath: []string{"server", "branding", "favicon_url"},
			canonical:  []string{"server", "branding", "favicon"},
		},
		{
			name:       "escaped footer text",
			legacyYAML: "server:\n  branding:\n    footer_text: '<legacy>'\n",
			legacyPath: []string{"server", "branding", "footer_text"},
			canonical:  []string{"server", "branding", "content", "footer", "body"},
		},
		{
			name:       "admin email",
			legacyYAML: "server:\n  admin:\n    email: legacy@example.test\n",
			legacyPath: []string{"server", "admin", "email"},
			canonical:  []string{"server", "contact", "admin", "email"},
		},
		{
			name:       "DNS provider",
			legacyYAML: "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n",
			legacyPath: []string{"server", "ssl", "dns01", "provider"},
			canonical:  []string{"server", "ssl", "letsencrypt", "dns_provider"},
		},
		{
			name:       "LetsEncrypt DNS provider",
			legacyYAML: "server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n",
			legacyPath: []string{"server", "ssl", "letsencrypt", "provider"},
			canonical:  []string{"server", "ssl", "letsencrypt", "dns_provider"},
		},
		{
			name:       "consent message",
			legacyYAML: "server:\n  web:\n    cookie_consent:\n      message: Legacy\n",
			legacyPath: []string{"server", "web", "cookie_consent", "message"},
			canonical:  []string{"server", "privacy", "consent", "message"},
		},
		{
			name:       "consent policy",
			legacyYAML: "server:\n  web:\n    cookie_consent:\n      policy_url: /legacy\n",
			legacyPath: []string{"server", "web", "cookie_consent", "policy_url"},
			canonical:  []string{"server", "privacy", "consent", "policy", "url"},
		},
		{
			name:       "security-header HSTS",
			legacyYAML: "server:\n  security_headers:\n    hsts: false\n",
			legacyPath: []string{"server", "security_headers", "hsts"},
			canonical:  []string{"web", "hsts", "enabled"},
		},
		{
			name:       "security-header HSTS max age",
			legacyYAML: "server:\n  security_headers:\n    hsts_max_age: 86400\n",
			legacyPath: []string{"server", "security_headers", "hsts_max_age"},
			canonical:  []string{"web", "hsts", "max_age_seconds"},
		},
		{
			name:       "security HSTS",
			legacyYAML: "server:\n  security:\n    hsts:\n      enabled: true\n",
			legacyPath: []string{"server", "security", "hsts", "enabled"},
			canonical:  []string{"web", "hsts", "enabled"},
		},
		{
			name:       "NEL",
			legacyYAML: "server:\n  security:\n    nel:\n      enabled: true\n",
			legacyPath: []string{"server", "security", "nel", "enabled"},
			canonical:  []string{"web", "headers", "nel", "enabled"},
		},
		{
			name:       "clear-site-data",
			legacyYAML: "server:\n  security:\n    headers:\n      clear_site_data:\n        enabled: true\n",
			legacyPath: []string{"server", "security", "headers", "clear_site_data", "enabled"},
			canonical:  []string{"web", "headers", "clear_site_data", "enabled"},
		},
		{
			name:       "database primary settings",
			legacyYAML: "database:\n  primary:\n    driver: sqlite\n    url: local.db\n",
			legacyPath: []string{"database", "primary", "driver"},
			canonical:  []string{"server", "database", "driver"},
		},
		{
			name:       "description",
			legacyYAML: "server:\n  description: Legacy description\n",
			legacyPath: []string{"server", "description"},
			canonical:  []string{"server", "branding", "description"},
		},
		{
			name:       "SEO description fallback",
			legacyYAML: "server:\n  seo:\n    default_description: Legacy description\n",
			legacyPath: []string{"server", "seo", "default_description"},
			canonical:  []string{"server", "branding", "description"},
		},
		{
			name:       "OpenGraph image",
			legacyYAML: "server:\n  seo:\n    opengraph:\n      image: /legacy.png\n",
			legacyPath: []string{"server", "seo", "opengraph", "image"},
			canonical:  []string{"server", "seo", "og_image"},
		},
		{
			name:       "web CSRF",
			legacyYAML: "web:\n  csrf:\n    enabled: true\n",
			legacyPath: []string{"web", "csrf", "enabled"},
			canonical:  []string{"server", "csrf", "enabled"},
		},
		{
			name:       "Twitter site",
			legacyYAML: "server:\n  seo:\n    twitter:\n      site: '@legacy'\n",
			legacyPath: []string{"server", "seo", "twitter", "site"},
			canonical:  []string{"server", "seo", "twitter_handle"},
		},
		{
			name:       "branding logo",
			legacyYAML: "server:\n  branding:\n    logo_url: /legacy.svg\n",
			legacyPath: []string{"server", "branding", "logo_url"},
			canonical:  []string{"server", "branding", "logo"},
		},
		{
			name:       "legacy web favicon",
			legacyYAML: "web:\n  favicon_url: /legacy.ico\n",
			legacyPath: []string{"web", "favicon_url"},
			canonical:  []string{"server", "branding", "favicon"},
		},
		{
			name:       "UI logo",
			legacyYAML: "web:\n  ui:\n    logo: /legacy.svg\n",
			legacyPath: []string{"web", "ui", "logo"},
			canonical:  []string{"server", "branding", "logo"},
		},
		{
			name:       "UI favicon",
			legacyYAML: "web:\n  ui:\n    favicon: /legacy.ico\n",
			legacyPath: []string{"web", "ui", "favicon"},
			canonical:  []string{"server", "branding", "favicon"},
		},
		{
			name:       "footer HTML",
			legacyYAML: "web:\n  footer:\n    custom_html: '<p>legacy</p>'\n",
			legacyPath: []string{"web", "footer", "custom_html"},
			canonical:  []string{"server", "branding", "content", "footer", "body"},
		},
		{
			name:       "about content",
			legacyYAML: "server:\n  pages:\n    about:\n      content: Legacy\n",
			legacyPath: []string{"server", "pages", "about", "content"},
			canonical:  []string{"server", "branding", "content", "about", "body"},
		},
		{
			name:       "privacy content",
			legacyYAML: "server:\n  pages:\n    privacy:\n      content: Legacy\n",
			legacyPath: []string{"server", "pages", "privacy", "content"},
			canonical:  []string{"server", "branding", "content", "privacy", "body"},
		},
		{
			name:       "terms content",
			legacyYAML: "server:\n  pages:\n    terms:\n      content: Legacy\n",
			legacyPath: []string{"server", "pages", "terms", "content"},
			canonical:  []string{"server", "branding", "content", "terms", "body"},
		},
		{
			name:       "HTTPS port fold",
			legacyYAML: "server:\n  port: 8080\n  https_port: 8443\n",
			legacyPath: []string{"server", "https_port"},
			canonical:  []string{"server", "port"},
		},
		{
			name:       "Let's Encrypt DNS provider",
			legacyYAML: "server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n",
			legacyPath: []string{"server", "ssl", "letsencrypt", "provider"},
			canonical:  []string{"server", "ssl", "letsencrypt", "dns_provider"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			serverPath := filepath.Join(root, "server.yml")
			dropinDir := filepath.Join(root, "server.d")
			if err := os.Mkdir(dropinDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(serverPath, []byte(test.legacyYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			overrides := map[string]any{}
			var expected any = "operator canonical value"
			switch strings.Join(test.canonical, ".") {
			case "server.logs.level":
				expected = "warn"
			case "server.database.driver":
				expected = "libsql"
			case "server.csrf.enabled", "web.hsts.enabled", "web.headers.nel.enabled", "web.headers.clear_site_data.enabled":
				expected = false
			case "web.hsts.max_age_seconds":
				expected = 86400
			case "web.ui.accent":
				expected = "#654321"
			case "server.port":
				expected = "9090,9443"
			case "server.ssl.letsencrypt.dns_provider":
				expected = "route53"
			}
			putPath(overrides, test.canonical, expected)
			overrideYAML, err := yaml.Marshal(overrides)
			if err != nil {
				t.Fatal(err)
			}
			dropinPath := filepath.Join(dropinDir, "zz-operator.yml")
			if err := os.WriteFile(dropinPath, overrideYAML, 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := MigrateConfiguration(serverPath); err != nil {
				t.Fatalf("migrate configuration: %v", err)
			}
			gotDropIn, err := readMigrationMap(dropinPath)
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := getPath(gotDropIn, test.canonical); !ok || !reflect.DeepEqual(got, expected) {
				t.Fatalf("canonical drop-in value at %v = %#v, want %#v", test.canonical, got, expected)
			}
			gotServer, err := readMigrationMap(serverPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := getPath(gotServer, test.legacyPath); exists {
				t.Fatalf("legacy source path %v remains in server.yml: %#v", test.legacyPath, gotServer)
			}
		})
	}
}

func TestLegacyWebAliasesAreRenamedInTheirSource(t *testing.T) {
	values, err := decodeYAMLMap([]byte("web:\n  csrf:\n    enabled: true\n  favicon_url: /legacy.ico\n  ui:\n    logo: /legacy.svg\n    favicon: /legacy-favicon.ico\n  footer:\n    custom_html: '<p>legacy</p>'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyKeys(values); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"web", "csrf"}, {"web", "favicon_url"}, {"web", "ui", "logo"}, {"web", "ui", "favicon"}, {"web", "footer", "custom_html"}} {
		if _, exists := getPath(values, path); exists {
			t.Errorf("legacy web path %v remains after migration", path)
		}
	}
	for _, path := range [][]string{{"server", "csrf", "enabled"}, {"server", "branding", "favicon"}, {"server", "branding", "logo"}, {"server", "branding", "content", "footer", "format"}, {"server", "branding", "content", "footer", "body"}} {
		if _, exists := getPath(values, path); !exists {
			t.Errorf("canonical value %v was not migrated", path)
		}
	}
}

func TestLegacyDropInDoesNotOverrideLaterCanonicalDropIn(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("server:\n  logs:\n    level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dropinDir, "10-legacy.yml")
	legacyOriginal := []byte("server:\n  logging:\n    level: debug\n")
	if err := os.WriteFile(legacyPath, legacyOriginal, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath+".bak", []byte("stale backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	canonicalPath := filepath.Join(dropinDir, "20-canonical.yml")
	if err := os.WriteFile(canonicalPath, []byte("server:\n  logs:\n    level: error\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if changed, err := MigrateConfiguration(serverPath); err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed", changed, err)
	}
	config, err := LoadReadOnly(serverPath)
	if err != nil {
		t.Fatalf("load migrated configuration: %v", err)
	}
	if config.Server.Logs.Level != "error" {
		t.Fatalf("effective log level = %q, want later canonical value error", config.Server.Logs.Level)
	}
	legacy, err := readMigrationMap(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(legacy, []string{"server", "logging"}); exists {
		t.Fatal("legacy alias remains after migration")
	}
	backup, err := os.ReadFile(legacyPath + ".bak")
	if err != nil {
		t.Fatalf("read legacy drop-in backup: %v", err)
	}
	if !reflect.DeepEqual(backup, legacyOriginal) {
		t.Fatalf("legacy drop-in backup = %q, want original %q", backup, legacyOriginal)
	}
	backupInfo, err := os.Stat(legacyPath + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if backupInfo.Mode().Perm() != 0o600 {
		t.Fatalf("legacy drop-in backup mode = %o, want 600", backupInfo.Mode().Perm())
	}
	canonical, err := readMigrationMap(canonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, exists := getPath(canonical, []string{"server", "logs", "level"}); !exists || got != "error" {
		t.Fatalf("later canonical drop-in value = %#v, want error", got)
	}
}

func TestLegacyDatabaseMigrationPreservesUnshadowedPrimaryFields(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("database:\n  primary:\n    driver: sqlite\n    url: libsql://db.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "zz-operator.yml"), []byte("server:\n  database:\n    driver: libsql\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatalf("migrate configuration: %v", err)
	}

	cfg, err := LoadReadOnly(serverPath)
	if err != nil {
		t.Fatalf("load migrated configuration: %v", err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.example.test" {
		t.Fatalf("effective database settings = (%q, %q), want (libsql, libsql://db.example.test)", cfg.Server.Database.Driver, cfg.Server.Database.URL)
	}
}

func TestLegacyLoggingMigrationPreservesPartialCanonicalDropIn(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := []byte("server:\n  logging:\n    api:\n      filename: api.log\n      format: json\n      rotate: weekly\n      keep: 4\n")
	if err := os.WriteFile(serverPath, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	dropinPath := filepath.Join(dropinDir, "50-logging.yml")
	if err := os.WriteFile(dropinPath, []byte("server:\n  logs:\n    api:\n      format: apache\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatalf("migrate configuration: %v", err)
	}

	server, err := readMigrationMap(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	migratedServer, err := readMigrationMap(serverPath)
	if err != nil {
		t.Fatalf("read migrated server.yml: %v", err)
	}
	for field, want := range map[string]any{"filename": "api.log", "rotate": "weekly", "keep": 4} {
		got, ok := getPath(migratedServer, []string{"server", "logs", "api", field})
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("in-place migrated server.yml sibling %s = %#v, want %#v", field, got, want)
		}
	}
	if _, ok := getPath(migratedServer, []string{"server", "logs", "api", "format"}); ok {
		t.Fatal("overridden legacy format was retained in lower-precedence server.yml")
	}
	if _, ok := getPath(server, []string{"server", "logging"}); ok {
		t.Fatal("legacy logging section remains in server.yml")
	}
	dropin, err := readMigrationMap(dropinPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := getPath(dropin, []string{"server", "logs", "api", "format"}); !ok || got != "apache" {
		t.Fatalf("canonical drop-in format = %#v, want apache", got)
	}
}

func TestLegacySEODefaultFillsEmptyCanonicalValueAfterPrecedence(t *testing.T) {
	for _, test := range []struct {
		name, input, path, want string
	}{
		{name: "title", input: "server:\n  branding:\n    title: ''\n  seo:\n    default_title: Legacy title\n", path: "title", want: "Legacy title"},
		{name: "description", input: "server:\n  branding:\n    description: ''\n  seo:\n    default_description: Legacy description\n", path: "description", want: "Legacy description"},
	} {
		t.Run(test.name, func(t *testing.T) {
			original, err := decodeYAMLMap([]byte(test.input))
			if err != nil {
				t.Fatal(err)
			}
			migrated := cloneYAMLMap(original)
			if err := migrateLegacyKeys(migrated); err != nil {
				t.Fatal(err)
			}
			sources := map[string]map[string]any{"server.yml": migrated}
			originals := map[string]map[string]any{"server.yml": original}
			applyLegacyCanonicalPrecedence(sources, originals, []string{"server.yml"}, nil)
			got, ok := getPath(sources["server.yml"], []string{"server", "branding", test.path})
			if !ok || got != test.want {
				t.Fatalf("migrated default %s = %v, want %s", test.path, got, test.want)
			}
		})
	}
}

func TestMigrateLegacyScalarSchedulesPreservesUnknownAndCanonicalValues(t *testing.T) {
	values, err := decodeYAMLMap([]byte(`server:
  schedule:
    backup_daily: "  15 3 * * *  "
    update_check: "0 7 * * *"
    unknown_task: "0 1 * * *"
    database_check: false
  scheduler:
    tasks:
      update_check:
        schedule: "0 8 * * *"
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyKeys(values); err != nil {
		t.Fatal(err)
	}
	if got, ok := nestedValue(values, "server", "scheduler", "tasks", "backup_daily", "schedule"); !ok || got != "  15 3 * * *  " {
		t.Fatalf("legacy schedule = %v, want exact legacy value", got)
	}
	if got, ok := nestedValue(values, "server", "scheduler", "tasks", "update_check", "schedule"); !ok || got != "0 8 * * *" {
		t.Fatalf("canonical schedule = %v, want canonical value", got)
	}
	if got, ok := nestedValue(values, "server", "schedule", "unknown_task"); !ok || got != "0 1 * * *" {
		t.Fatalf("unknown legacy schedule = %v, want retained value", got)
	}
	if got, ok := nestedValue(values, "server", "schedule", "database_check"); !ok || got != false {
		t.Fatalf("malformed legacy schedule = %v, want retained value", got)
	}
}

func TestMigrationBacksUpRetainedUnknownLegacyScheduleWithoutOtherChanges(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	original := []byte("server:\n  schedule:\n    unknown_task: \"0 1 * * *\"\n")
	if err := os.WriteFile(serverPath, original, 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := MigrateConfiguration(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("migration did not report creation of the required legacy-value backup")
	}
	backupPath := serverPath + ".bak"
	backup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != string(original) {
		t.Fatalf("backup = %q, want original server.yml %q", backup, original)
	}
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup permissions = %o, want 600", info.Mode().Perm())
	}

	changed, err = MigrateConfiguration(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("second migration reported a change for an identical backup")
	}
	after, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("backup changed on repeated migration: %q", after)
	}
}

func TestMigrationReplacesSymlinkAtLegacyScheduleBackupPath(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	original := []byte("server:\n  schedule:\n    unknown_task: \"0 1 * * *\"\n")
	if err := os.WriteFile(serverPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "unrelated")
	if err := os.WriteFile(target, []byte("unrelated contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath := serverPath + ".bak"
	if err := os.Symlink(target, backupPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	changed, err := MigrateConfiguration(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("migration did not replace the symlink backup")
	}
	info, err := os.Lstat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %v, want regular file with mode 0600", info.Mode())
	}
	contents, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(original) {
		t.Fatalf("backup = %q, want original server.yml %q", contents, original)
	}
	targetContents, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(targetContents) != "unrelated contents" {
		t.Fatalf("symlink target was modified: %q", targetContents)
	}
}

func TestMigrationLeavesUnspecifiedServerKeyInPlace(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	original := []byte("server:\n  auto_update: true\n")
	if err := os.WriteFile(serverPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := MigrateConfiguration(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatalf("migration changed an unspecified server key: %q", actual)
	}
	if string(actual) != string(original) {
		t.Fatalf("server.yml changed to %q, want original value", actual)
	}
}

func TestLegacyRenameDoesNotMaterializeOverriddenCanonicalValue(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	server := "server:\n  title: Legacy title\n  port: 8080\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	brandingPath := filepath.Join(dropinDir, "branding.yml")
	if err := os.WriteFile(brandingPath, []byte("server:\n  branding:\n    title: Operator title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	var migrated map[string]any
	if err := yaml.Unmarshal(data, &migrated); err != nil {
		t.Fatal(err)
	}
	if _, exists := nestedValue(migrated, "server", "branding", "title"); exists {
		t.Fatal("legacy value was materialized in server.yml despite the canonical drop-in")
	}
	if _, exists := nestedValue(migrated, "server", "title"); exists {
		t.Fatal("legacy source key was not removed after the canonical value won")
	}
	data, err = os.ReadFile(brandingPath)
	if err != nil {
		t.Fatal(err)
	}
	var branding map[string]any
	if err := yaml.Unmarshal(data, &branding); err != nil {
		t.Fatal(err)
	}
	if got, ok := nestedValue(branding, "server", "branding", "title"); !ok || got != "Operator title" {
		t.Fatalf("canonical drop-in title = %v, want operator value", got)
	}
}

func TestLegacyRenameKeepsCanonicalValueAcrossLowerPrecedenceFiles(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	server := "server:\n  branding:\n    title: Canonical title\n  port: 8080\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dropinDir, "90-legacy.yml")
	if err := os.WriteFile(legacyPath, []byte("server:\n  title: Legacy title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatal(err)
	}
	legacyData, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := yaml.Unmarshal(legacyData, &legacy); err != nil {
		t.Fatal(err)
	}
	if _, ok := nestedValue(legacy, "server", "branding", "title"); ok {
		t.Fatal("shadowed legacy title was copied into the drop-in")
	}
	if _, err := os.Stat(filepath.Join(dropinDir, "branding.yml")); !os.IsNotExist(err) {
		t.Fatalf("migration created an area file: %v", err)
	}
}

func TestMigrateConfigurationEncryptsDNSCredentialsWithGeneratedKey(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  ssl:\n    letsencrypt:\n      dns_credentials:\n        CF_DNS_API_TOKEN: plaintext-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := MigrateConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed without startup error", changed, err)
	}
	secretData, err := os.ReadFile(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var secrets map[string]any
	if err := yaml.Unmarshal(secretData, &secrets); err != nil {
		t.Fatal(err)
	}
	keyValue, ok := nestedValue(secrets, "server", "security", "encryption_key")
	if !ok {
		t.Fatal("migration did not create an encryption key")
	}
	key, err := hex.DecodeString(keyValue.(string))
	if err != nil || len(key) != 32 {
		t.Fatalf("generated encryption key is invalid: %v", err)
	}
	storedValue, ok := nestedValue(secrets, "server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN")
	if !ok {
		t.Fatal("DNS credential was not moved to secrets.yml")
	}
	stored := storedValue.(string)
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatal("DNS credential was not encrypted at rest")
	}
	plain, err := ssl.DecryptCredential(key, stored)
	if err != nil || plain != "plaintext-value" {
		t.Fatalf("DNS credential decryption = (%q, %v)", plain, err)
	}
	previousPath := configPath
	t.Cleanup(func() {
		mu.Lock()
		configPath = previousPath
		mu.Unlock()
	})
	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]; got != stored {
		t.Fatalf("loaded DNS credential = %q, want encrypted secret value", got)
	}
}

func TestPersistDNSCredentialsWritesSecretsFile(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  ssl:\n    letsencrypt:\n      dns_provider: cloudflare\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets.yml"), []byte("server:\n  token: adm_0123456789abcdefghijklmnopqrstuv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	previousPath := configPath
	configPath = serverPath
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		configPath = previousPath
		mu.Unlock()
	})

	credentials := map[string]string{"CF_DNS_API_TOKEN": "enc:v1:encrypted-value"}
	if err := PersistDNSCredentials(credentials); err != nil {
		t.Fatal(err)
	}
	secrets, err := readMigrationMap(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN"}); !ok || got != credentials["CF_DNS_API_TOKEN"] {
		t.Fatalf("persisted DNS credential = %v, want value in secrets.yml", got)
	}
	server, err := readMigrationMap(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(server, []string{"server", "ssl", "letsencrypt", "dns_credentials"}); exists {
		t.Fatal("DNS credential persistence wrote secret material to server.yml")
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsToFlatSecretMap(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	key := make([]byte, 32)
	for index := range key {
		key[index] = byte(index + 1)
	}
	legacyJSON := `{"CF_DNS_API_TOKEN":"legacy-token","CF_ZONE_ID":"zone-1"}`
	legacyCipher, err := ssl.EncryptCredential(key, legacyJSON)
	if err != nil {
		t.Fatal(err)
	}
	server := "server:\n  security:\n    encryption_key: " + hex.EncodeToString(key) + "\n  ssl:\n    dns01:\n      provider: cloudflare\n      credentials_encrypted: '" + legacyCipher + "'\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := MigrateConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed without startup error", changed, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var secrets map[string]any
	if err := yaml.Unmarshal(data, &secrets); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]string{"CF_DNS_API_TOKEN": "legacy-token", "CF_ZONE_ID": "zone-1"} {
		value, ok := nestedValue(secrets, "server", "ssl", "letsencrypt", "dns_credentials", name)
		if !ok {
			t.Fatalf("flat credential %q is missing", name)
		}
		stored, ok := value.(string)
		if !ok || !strings.HasPrefix(stored, "enc:v1:") {
			t.Fatalf("credential %q is not encrypted: %v", name, value)
		}
		plain, err := ssl.DecryptCredential(key, stored)
		if err != nil || plain != expected {
			t.Fatalf("credential %q decrypts to (%q, %v)", name, plain, err)
		}
	}
	if _, ok := nestedValue(secrets, "server", "ssl", "letsencrypt", "dns_credentials", "cloudflare"); ok {
		t.Fatal("credentials were nested under the provider name")
	}
	updated, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), legacyCipher) {
		t.Fatal("successfully migrated legacy ciphertext remains in server.yml")
	}
	if ConfigurationMigrationDegraded() {
		t.Fatal("successful migration marked configuration degraded")
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsFromLaterSources(t *testing.T) {
	for _, source := range []string{"server.d/20-legacy.yml", "secrets.yml"} {
		t.Run(source, func(t *testing.T) {
			root := t.TempDir()
			serverPath := filepath.Join(root, "server.yml")
			key := make([]byte, 32)
			for index := range key {
				key[index] = byte(index + 1)
			}
			legacyJSON := `{"CF_DNS_API_TOKEN":"legacy-token"}`
			legacyCipher, err := ssl.EncryptCredential(key, legacyJSON)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(serverPath, []byte("server:\n  port: '8080'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			legacyYAML := "server:\n  ssl:\n    letsencrypt:\n      dns_provider: cloudflare\n      credentials_encrypted: '" + legacyCipher + "'\n"
			legacyPath := filepath.Join(root, filepath.FromSlash(source))
			if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if source == "secrets.yml" {
				legacyYAML = "server:\n  security:\n    encryption_key: " + hex.EncodeToString(key) + "\n  ssl:\n    letsencrypt:\n      dns_provider: cloudflare\n      credentials_encrypted: '" + legacyCipher + "'\n"
			}
			if err := os.WriteFile(legacyPath, []byte(legacyYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if source != "secrets.yml" {
				if err := os.WriteFile(filepath.Join(root, "secrets.yml"), []byte("server:\n  security:\n    encryption_key: "+hex.EncodeToString(key)+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			changed, err := MigrateConfiguration(serverPath)
			if err != nil || !changed {
				t.Fatalf("migration = (%v, %v), want changed without startup error", changed, err)
			}
			secrets, err := readMigrationMap(filepath.Join(root, "secrets.yml"))
			if err != nil {
				t.Fatal(err)
			}
			stored, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN"})
			if !ok {
				t.Fatal("migrated DNS credential is missing from secrets.yml")
			}
			encoded, ok := stored.(string)
			if !ok || !strings.HasPrefix(encoded, "enc:v1:") {
				t.Fatalf("migrated DNS credential is not encrypted: %v", stored)
			}
			plain, err := ssl.DecryptCredential(key, encoded)
			if err != nil || plain != "legacy-token" {
				t.Fatalf("migrated DNS credential decrypts to (%q, %v)", plain, err)
			}
			migratedSource, err := readMigrationMap(legacyPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := getPath(migratedSource, []string{"server", "ssl", "letsencrypt", "credentials_encrypted"}); exists {
				t.Fatalf("legacy encrypted DNS credentials remain in %s", source)
			}
			if ConfigurationMigrationDegraded() {
				t.Fatal("successful migration marked configuration degraded")
			}
		})
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsFailurePreservesSourceAndDegrades(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	legacyCipher, err := ssl.EncryptCredential(make([]byte, 32), `{"CF_DNS_API_TOKEN":"secret"}`)
	if err != nil {
		t.Fatal(err)
	}
	server := "server:\n  ssl:\n    letsencrypt:\n      dns_provider: cloudflare\n      credentials_encrypted: '" + legacyCipher + "'\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatalf("migration should continue in degraded mode: %v", err)
	}
	if !ConfigurationMigrationDegraded() {
		t.Fatal("failed migration did not mark configuration degraded")
	}
	data, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	var source map[string]any
	if err := yaml.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	if value, ok := nestedValue(source, "server", "ssl", "letsencrypt", "credentials_encrypted"); !ok || value != legacyCipher {
		t.Fatal("failed legacy value was not preserved in its source")
	}
	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatalf("server backup missing: %v", err)
	}
	if string(backup) != server {
		t.Fatal("server backup does not match original source")
	}
	if strings.Contains(string(data), `{"CF_DNS_API_TOKEN":"secret"}`) {
		t.Fatal("plaintext DNS credential was written to server.yml")
	}
}

func TestMigrateLegacyEncryptedDNSCredentialCollisionPreservesSourceAndDegrades(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	for index := range key {
		key[index] = byte(index + 1)
	}
	legacyCipher, err := ssl.EncryptCredential(key, `{"CF_DNS_API_TOKEN":"legacy"}`)
	if err != nil {
		t.Fatal(err)
	}
	existingCipher, err := ssl.EncryptCredential(key, "existing")
	if err != nil {
		t.Fatal(err)
	}
	server := "server:\n  security:\n    encryption_key: " + hex.EncodeToString(key) + "\n  ssl:\n    letsencrypt:\n      dns_provider: cloudflare\n      credentials_encrypted: '" + legacyCipher + "'\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	dropin := "server:\n  ssl:\n    letsencrypt:\n      dns_credentials:\n        CF_DNS_API_TOKEN: '" + existingCipher + "'\n"
	if err := os.WriteFile(filepath.Join(dropinDir, "20-existing.yml"), []byte(dropin), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := MigrateConfiguration(serverPath); err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want preserved degraded migration", changed, err)
	}
	if !ConfigurationMigrationDegraded() {
		t.Fatal("collision did not mark configuration degraded")
	}
	currentServer, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(currentServer), legacyCipher) {
		t.Fatal("legacy ciphertext was not preserved in its source")
	}
	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatalf("server backup missing: %v", err)
	}
	if string(backup) != server {
		t.Fatal("server backup does not match original source")
	}
	secrets, err := readMigrationMap(filepath.Join(root, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN"})
	if !ok || stored != existingCipher {
		t.Fatalf("existing canonical credential = %v, want unchanged encrypted value", stored)
	}
	if strings.Contains(string(currentServer), `{"CF_DNS_API_TOKEN":"legacy"}`) {
		t.Fatal("plaintext DNS credential was written to server.yml")
	}
}

func TestLegacyDNSCredentialCollisionKeepsLegacyValue(t *testing.T) {
	key := make([]byte, 32)
	legacy, err := ssl.EncryptCredential(key, `{"CF_DNS_API_TOKEN":"legacy"}`)
	if err != nil {
		t.Fatal(err)
	}
	source := map[string]any{}
	putPath(source, []string{"server", "ssl", "letsencrypt", "dns_provider"}, "cloudflare")
	putPath(source, []string{"server", "ssl", "letsencrypt", "credentials_encrypted"}, legacy)
	secrets := map[string]any{}
	putPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN"}, "enc:v1:existing")
	sources := map[string]map[string]any{"server.yml": source}
	changed, err := migrateLegacyDNSCredentials(sources, []string{"server.yml"}, secrets, key)
	if err == nil || changed {
		t.Fatalf("migration = (%v, %v), want collision error without changes", changed, err)
	}
	if value, ok := getPath(source, []string{"server", "ssl", "letsencrypt", "credentials_encrypted"}); !ok || value != legacy {
		t.Fatal("collision removed or altered the legacy source value")
	}
	if value, ok := getPath(secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials", "CF_DNS_API_TOKEN"}); !ok || value != "enc:v1:existing" {
		t.Fatal("collision altered the existing canonical credential")
	}
}

func TestDecodeLegacyDNSCredentialFieldsRejectsAmbiguousJSON(t *testing.T) {
	for _, input := range []string{
		`{"CF_DNS_API_TOKEN":"first","CF_DNS_API_TOKEN":"second"}`,
		`{"CF_DNS_API_TOKEN":null}`,
		`{"CF_DNS_API_TOKEN":"token"} trailing`,
		`[]`,
	} {
		if fields, err := decodeLegacyDNSCredentialFields([]byte(input)); err == nil {
			t.Errorf("decodeLegacyDNSCredentialFields(%q) = %#v, want validation error", input, fields)
		}
	}
}

func TestFindUnknownConfigKeysReportsOnlyUndefinedPaths(t *testing.T) {
	data := []byte("server:\n  port: 8080\n  unknown_setting: true\n  ssl:\n    letsencrypt:\n      dns_credentials:\n        CUSTOM_DNS_TOKEN: secret\n  scheduler:\n    tasks:\n      custom_task:\n        schedule: '@daily'\n        enabled: true\nweb:\n  ui:\n    theme: dark\n")
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	unknown := findUnknownConfigKeys(document.Content[0], reflect.TypeOf(ServerConfig{}), "")
	if len(unknown) != 1 {
		t.Fatalf("unknown keys = %#v, want only server.unknown_setting", unknown)
	}
	if unknown[0].path != "server.unknown_setting" || unknown[0].line != 3 {
		t.Fatalf("unknown key = %#v, want server.unknown_setting at line 3", unknown[0])
	}
}

func TestLegacyKeyMigrationPreservesAndReportsUnknownSchedulerScalar(t *testing.T) {
	data := []byte("server:\n  scheduler:\n    typo: retained-value\n")
	values := map[string]any{}
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyKeys(values); err != nil {
		t.Fatalf("migrateLegacyKeys() error = %v", err)
	}
	if got, ok := getPath(values, []string{"server", "scheduler", "typo"}); !ok || got != "retained-value" {
		t.Fatalf("unknown scheduler value after migration = (%#v, %v), want retained-value", got, ok)
	}

	migratedData, err := yaml.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(migratedData, &document); err != nil {
		t.Fatal(err)
	}
	unknown := findUnknownConfigKeys(document.Content[0], reflect.TypeOf(ServerConfig{}), "")
	if len(unknown) != 1 || unknown[0].path != "server.scheduler.typo" || unknown[0].line != 3 {
		t.Fatalf("unknown scheduler keys = %#v, want server.scheduler.typo at line 3", unknown)
	}
}

func TestInvalidConfigTypeFallsBackWithoutDiscardingSiblingValues(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  port: 8080\n  address: 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sourcePath, line, ok := findConfigKeyLocation([]string{serverPath}, "server.port"); !ok || sourcePath != serverPath || line != 2 {
		t.Fatalf("configuration key location = (%q, %d, %v), want (%q, 2, true)", sourcePath, line, ok, serverPath)
	}
	defaultData, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defaults := map[string]any{}
	if err := yaml.Unmarshal(defaultData, &defaults); err != nil {
		t.Fatal(err)
	}
	values := cloneYAMLMap(defaults)
	server := values["server"].(map[string]any)
	server["port"] = 8080
	server["address"] = "127.0.0.1"
	normalizeInvalidConfigTypes(values, defaults, reflect.TypeOf(ServerConfig{}), serverPath, filepath.Join(root, "server.d"))
	server = values["server"].(map[string]any)
	if server["port"] != defaults["server"].(map[string]any)["port"] {
		t.Fatalf("invalid integer port = %v, want default %v", server["port"], defaults["server"].(map[string]any)["port"])
	}
	if server["address"] != "127.0.0.1" {
		t.Fatalf("valid sibling address = %v, want 127.0.0.1", server["address"])
	}
}

type testAppSecretStore map[string]string

func (store testAppSecretStore) GetAppSecret(name string) (string, bool, error) {
	value, ok := store[name]
	return value, ok, nil
}

func (store testAppSecretStore) SetAppSecret(name, value string) error {
	store[name] = value
	return nil
}

func TestMigrateLegacyAppSecretsImportsBeforeRemoving(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(serverPath, []byte(serverConfigHeader+"server:\n  port: '8080'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	securityPath := filepath.Join(dropinDir, "security.yml")
	if err := os.WriteFile(securityPath, []byte("server:\n  security:\n    installation_secret: legacy-secret\n    installation_secret_previous: prior-secret\n    installation_secret_previous_expires: '2030-01-01T00:00:00Z'\n    encryption_key_previous: old-key\n    encryption_key_previous_expires: '2031-01-01T00:00:00Z'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := testAppSecretStore{"installation_secret": "already-stored"}
	if err := MigrateLegacyAppSecrets(serverPath, store); err != nil {
		t.Fatal(err)
	}
	if store["installation_secret"] != "already-stored" || store["installation_secret_previous"] != "prior-secret" || store["installation_secret_previous_until"] != "2030-01-01T00:00:00Z" || store["encryption_key_previous"] != "old-key" || store["encryption_key_previous_until"] != "2031-01-01T00:00:00Z" {
		t.Fatalf("app secrets = %#v", store)
	}
	data, err := os.ReadFile(securityPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "installation_secret") || strings.Contains(string(data), "encryption_key_previous") {
		t.Fatalf("legacy secrets remain in config: %s", data)
	}
	if backup, err := os.ReadFile(securityPath + ".bak"); err != nil {
		t.Fatalf("drop-in backup missing: %v", err)
	} else if !bytes.Contains(backup, []byte("installation_secret: legacy-secret")) {
		t.Fatalf("drop-in backup does not preserve the original secret: %s", backup)
	}
}

func TestMigrateLegacyAppSecretsUsesSecretsFileAsLastSource(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	server := serverConfigHeader + "server:\n  security:\n    installation_secret: server-secret\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropinPath := filepath.Join(dropinDir, "security.yml")
	if err := os.WriteFile(dropinPath, []byte("server:\n  security:\n    installation_secret: dropin-secret\n    installation_secret_previous: dropin-previous\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(root, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte("server:\n  security:\n    installation_secret: secrets-secret\n    installation_secret_previous_expires: '2032-01-01T00:00:00Z'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := testAppSecretStore{}
	if err := MigrateLegacyAppSecrets(serverPath, store); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"installation_secret":                "secrets-secret",
		"installation_secret_previous":       "dropin-previous",
		"installation_secret_previous_until": "2032-01-01T00:00:00Z",
	}
	for name, value := range want {
		if store[name] != value {
			t.Errorf("app secret %s = %q, want %q", name, store[name], value)
		}
	}
	for _, path := range []string{serverPath, dropinPath, secretsPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		values, err := decodeYAMLMap(data)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := getPath(values, []string{"server", "security", "installation_secret"}); exists {
			t.Errorf("legacy installation_secret remains in %s", path)
		}
		if _, exists := getPath(values, []string{"server", "security", "installation_secret_previous"}); exists {
			t.Errorf("legacy installation_secret_previous remains in %s", path)
		}
		if _, exists := getPath(values, []string{"server", "security", "installation_secret_previous_expires"}); exists {
			t.Errorf("legacy installation_secret_previous_expires remains in %s", path)
		}
	}
}

func TestMigrationRemovesLegacyGeoIPEnabledSetting(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	legacy := "server:\n  geoip:\n    enabled: false\n    deny_countries: [CN]\n"
	if err := os.WriteFile(serverPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateConfiguration(serverPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "enabled:") {
		t.Fatalf("legacy GeoIP enable flag remains: %s", data)
	}
	if !strings.Contains(string(data), "deny_countries: [CN]") {
		t.Fatalf("country policy was not preserved in its original file: %s", data)
	}
	if _, err := os.Stat(filepath.Join(root, "server.d", "security.yml")); !os.IsNotExist(err) {
		t.Fatalf("migration created an unexpected area drop-in: %v", err)
	}
}

func nestedValue(root map[string]any, path ...string) (any, bool) {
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

func TestMigrateLegacyDNSProviderAliasPrecedence(t *testing.T) {
	tests := []struct {
		name           string
		serverYAML     string
		dropinYAML     string
		wantProvider   string
		wantDegraded   bool
		wantLegacyYAML bool
	}{
		{
			name:         "equal aliases in one source migrate once",
			serverYAML:   "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n    letsencrypt:\n      provider: cloudflare\n",
			wantProvider: "cloudflare",
		},
		{
			name:         "equal aliases across sources migrate once",
			serverYAML:   "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n",
			dropinYAML:   "server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n",
			wantProvider: "cloudflare",
		},
		{
			name:           "conflicting aliases in one source are preserved",
			serverYAML:     "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n    letsencrypt:\n      provider: route53\n",
			wantDegraded:   true,
			wantLegacyYAML: true,
		},
		{
			name:           "conflicting aliases across sources are preserved",
			serverYAML:     "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n",
			dropinYAML:     "server:\n  ssl:\n    letsencrypt:\n      provider: route53\n",
			wantDegraded:   true,
			wantLegacyYAML: true,
		},
		{
			name:         "canonical provider wins over conflicting aliases",
			serverYAML:   "server:\n  ssl:\n    dns01:\n      provider: cloudflare\n    letsencrypt:\n      provider: route53\n",
			dropinYAML:   "server:\n  ssl:\n    letsencrypt:\n      dns_provider: acme-provider\n",
			wantProvider: "acme-provider",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			serverPath := filepath.Join(root, "server.yml")
			dropinDir := filepath.Join(root, "server.d")
			if err := os.Mkdir(dropinDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(serverPath, []byte(test.serverYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			var dropinPath string
			if test.dropinYAML != "" {
				dropinPath = filepath.Join(dropinDir, "zz-provider.yml")
				if err := os.WriteFile(dropinPath, []byte(test.dropinYAML), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := MigrateConfiguration(serverPath); err != nil {
				t.Fatalf("MigrateConfiguration() error = %v", err)
			}
			if got := ConfigurationMigrationDegraded(); got != test.wantDegraded {
				t.Fatalf("ConfigurationMigrationDegraded() = %t, want %t", got, test.wantDegraded)
			}

			serverData, err := os.ReadFile(serverPath)
			if err != nil {
				t.Fatal(err)
			}
			var server map[string]any
			if err := yaml.Unmarshal(serverData, &server); err != nil {
				t.Fatal(err)
			}
			var dropin map[string]any
			if dropinPath != "" {
				dropinData, err := os.ReadFile(dropinPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := yaml.Unmarshal(dropinData, &dropin); err != nil {
					t.Fatal(err)
				}
			}
			if test.wantLegacyYAML {
				if _, ok := nestedValue(server, "server", "ssl", "dns01", "provider"); !ok {
					t.Fatal("conflicting dns01 provider alias was not preserved")
				}
				if _, ok := nestedValue(server, "server", "ssl", "letsencrypt", "provider"); !ok {
					if _, dropinAlias := nestedValue(dropin, "server", "ssl", "letsencrypt", "provider"); !dropinAlias {
						t.Fatal("conflicting letsencrypt provider alias was not preserved")
					}
				}
				return
			}
			if _, ok := nestedValue(server, "server", "ssl", "dns01", "provider"); ok {
				t.Fatal("legacy dns01 provider alias remains")
			}
			if _, ok := nestedValue(server, "server", "ssl", "letsencrypt", "provider"); ok {
				t.Fatal("legacy letsencrypt provider alias remains in server.yml")
			}
			if _, ok := nestedValue(dropin, "server", "ssl", "dns01", "provider"); ok {
				t.Fatal("legacy dns01 provider alias remains in drop-in")
			}
			if _, ok := nestedValue(dropin, "server", "ssl", "letsencrypt", "provider"); ok {
				t.Fatal("legacy letsencrypt provider alias remains in drop-in")
			}
			if test.wantProvider != "" {
				serverProvider, inServer := nestedValue(server, "server", "ssl", "letsencrypt", "dns_provider")
				dropinProvider, inDropin := nestedValue(dropin, "server", "ssl", "letsencrypt", "dns_provider")
				if inServer == inDropin {
					t.Fatalf("canonical provider must be stored in exactly one source; server=%v drop-in=%v", inServer, inDropin)
				}
				got := serverProvider
				if inDropin {
					got = dropinProvider
				}
				ok := inServer || inDropin
				if !ok || got != test.wantProvider {
					t.Fatalf("migrated canonical provider = %v, want %q", got, test.wantProvider)
				}
			}
		})
	}
}

func TestMigrateConfigurationPreservesThreeSourceSecretPrecedence(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("server:\n  token: server-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{
		"10-first.yml": "first-drop-in-token",
		"20-last.yml":  "last-drop-in-token",
	} {
		data := []byte("server:\n  token: " + token + "\n")
		if err := os.WriteFile(filepath.Join(dropinDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secretsPath := filepath.Join(root, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte("server:\n  token: secrets-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := MigrateConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migration = (%v, %v), want changed", changed, err)
	}
	secrets, err := readMigrationMap(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := getPath(secrets, []string{"server", "token"}); !ok || got != "secrets-token" {
		t.Fatalf("effective token = %v, want highest-precedence secrets.yml value", got)
	}
	for _, path := range []string{
		serverPath,
		filepath.Join(dropinDir, "10-first.yml"),
		filepath.Join(dropinDir, "20-last.yml"),
	} {
		values, err := readMigrationMap(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := getPath(values, []string{"server", "token"}); exists {
			t.Errorf("%s retained a duplicate token after migration", path)
		}
	}
	changed, err = MigrateConfiguration(serverPath)
	if err != nil || changed {
		t.Fatalf("second migration = (%v, %v), want idempotent (false, nil)", changed, err)
	}
}
