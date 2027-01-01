package config

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSemanticValidationWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "security:\n  blocklists:\n    action: invalid\n  allowlist:\n    - cidr: invalid-network\n"
	writeConfigTestFile(t, serverPath, contents)
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Server.Security.Blocklists.Action = "invalid"
	cfg.Server.Security.Allowlist = []AllowlistEntry{{CIDR: "invalid-network"}}
	validateConfigWithSources(cfg, serverPath)

	warning := output.String()
	for _, want := range []string{
		"server.yml:5: security.blocklists.action",
		`server.yml:7: "security.allowlist[0].cidr"`,
	} {
		if !strings.Contains(warning, want) {
			t.Fatalf("semantic validation warning lacks %q: %s", want, warning)
		}
	}
}

func TestInvalidEmailEventWarningIncludesListItemSource(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "notify:\n  email:\n    events:\n      - security_alert\n      - invalid-event\n"
	writeConfigTestFile(t, serverPath, contents)
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Server.Notifications.Email.Events) != 1 || cfg.Server.Notifications.Email.Events[0] != "security_alert" {
		t.Fatalf("invalid event was not skipped while preserving valid entries: %#v", cfg.Server.Notifications.Email.Events)
	}
	if warning := output.String(); !strings.Contains(warning, `server.yml:7: "notify.email.events[1]"`) {
		t.Fatalf("invalid email event warning lacks its exact source location: %s", warning)
	}
}

func TestAllowlistEntryWithNonTextDescriptionUsesEmptyDefaultWithSourceWarning(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "server: {}\n")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `security:
    allowlist:
      - cidr: 192.0.2.1
        description: valid first
      - cidr: 192.0.2.2
        description: 42
      - cidr: 192.0.2.3
        description: valid last
    ip_block:
      addresses:
        - cidr: 198.51.100.1
          description: valid first
        - cidr: 198.51.100.2
          description: 42
        - cidr: 198.51.100.3
          description: valid last
`)
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Server.Security.Allowlist) != 2 || cfg.Server.Security.Allowlist[0].CIDR != "192.0.2.1/32" || cfg.Server.Security.Allowlist[1].CIDR != "192.0.2.3/32" {
		t.Fatalf("allowlist did not skip the malformed description and preserve valid neighbors: %#v", cfg.Server.Security.Allowlist)
	}
	if len(cfg.Server.Security.IPBlock.Addresses) != 2 || cfg.Server.Security.IPBlock.Addresses[0].CIDR != "198.51.100.1/32" || cfg.Server.Security.IPBlock.Addresses[1].CIDR != "198.51.100.3/32" {
		t.Fatalf("blocked IP list retained malformed entry or lost valid neighbors: %#v", cfg.Server.Security.IPBlock.Addresses)
	}
	warning := output.String()
	for _, want := range []string{`security.yml:6: "security.allowlist[1].description"`, `security.yml:14: "security.ip_block.addresses[1].description"`} {
		if strings.Count(warning, want) != 1 {
			t.Errorf("malformed entry warning should identify only its field and source %q: %s", want, warning)
		}
	}
}

func TestPermanentIPBlockUsesCurrentKeyWithoutLegacyMigration(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	original := []byte("server:\n  spec_version: \"" + SpecVersion + "\"\nsecurity:\n  blocked_ips:\n    - cidr: 192.0.2.1\n  ip_block:\n    addresses:\n      - cidr: 198.51.100.9\n")
	writeConfigTestFile(t, serverPath, string(original))

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Server.Security.IPBlock.Addresses) != 1 || cfg.Server.Security.IPBlock.Addresses[0].CIDR != "198.51.100.9/32" {
		t.Fatalf("current permanent IP block setting = %#v", cfg.Server.Security.IPBlock.Addresses)
	}

	saved, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "blocked_ips") || !strings.Contains(string(saved), "ip_block:") {
		t.Fatalf("saved config did not remove the obsolete key and keep the current key: %s", saved)
	}
	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backup, original) {
		t.Fatalf("obsolete-key backup = %q, want original config %q", backup, original)
	}
}

func TestAllowlistEntriesWithMalformedCIDRFieldsAreSkippedOnce(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "server: {}\n")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `security:
    allowlist:
      - cidr: 192.0.2.1
      - cidr: 42
      - description: missing cidr
      - malformed-entry
      - cidr: 192.0.2.5
`)
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Server.Security.Allowlist) != 2 || cfg.Server.Security.Allowlist[0].CIDR != "192.0.2.1/32" || cfg.Server.Security.Allowlist[1].CIDR != "192.0.2.5/32" {
		t.Fatalf("malformed entries were not skipped or valid neighbors were lost: %#v", cfg.Server.Security.Allowlist)
	}
	warning := output.String()
	for _, want := range []string{
		`security.yml:4: "security.allowlist[1].cidr"`,
		`security.yml:5: "security.allowlist[2].cidr"`,
		`security.yml:6: "security.allowlist[3]"`,
	} {
		if strings.Count(warning, want) != 1 {
			t.Errorf("malformed entry warning should identify exactly one source %q: %s", want, warning)
		}
	}
	if strings.Count(warning, "security.allowlist[") != 3 {
		t.Fatalf("expected one warning per malformed entry, got: %s", warning)
	}
}

func TestBlocklistSourceConfigPreservesHyphenatedID(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "server: {}\n")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `security:
    blocklists:
      extra_sources:
        - id: threat-feed-v2
          type: ip
          url: https://example.test/feed
          format: cidr
          enabled: true
        - id: auto-feed
          type: domain
          url: https://example.test/domains
          enabled: true
`)
	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	sources := cfg.Server.Security.Blocklists.ExtraSources
	if len(sources) != 2 || sources[0].ID != "threat-feed-v2" || sources[0].Format != "cidr" || sources[1].ID != "auto-feed" || sources[1].Format != "auto" {
		t.Fatalf("hyphenated blocklist source was discarded: %#v", cfg.Server.Security.Blocklists.ExtraSources)
	}
}

func TestRequiredSchedulerTaskWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "scheduler:\n  ip_block_cleanup:\n    enabled: false\n")
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.Scheduler.Tasks["ip_block_cleanup"].Enabled {
		t.Fatal("required ip_block_cleanup task was left disabled")
	}
	for _, want := range []string{"scheduler.ip_block_cleanup.enabled", "cannot be disabled"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("required task warning lacks %q: %s", want, output.String())
		}
	}
}

func TestDynamicSemanticValidationWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "branding:\n" +
		"    logo: javascript:alert(1)\n" +
		"geoip:\n" +
		"    deny_countries: [USA]\n" +
		"    unknown_behavior: invalid\n" +
		"    presets:\n" +
		"      custom: [USA]\n" +
		"security:\n" +
		"    ip_block:\n" +
		"      addresses:\n" +
		"        - cidr: invalid-network\n" +
		"seo:\n" +
		"    meta_tags:\n" +
		"      Bad-Key: value\n" +
		"      Bad.Key: value\n" +
		"      Bad/Key: value\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Server.Branding.Logo = "javascript:alert(1)"
	cfg.Server.GeoIP.DenyCountries = []string{"USA"}
	cfg.Server.GeoIP.UnknownBehavior = "invalid"
	cfg.Server.GeoIP.Presets["custom"] = []string{"USA"}
	cfg.Server.Security.IPBlock.Addresses = []AllowlistEntry{{CIDR: "invalid-network"}}
	cfg.Server.SEO.MetaTags["Bad-Key"] = "value"
	cfg.Server.SEO.MetaTags["Bad.Key"] = "value"
	cfg.Server.SEO.MetaTags["Bad/Key"] = "value"
	validateConfigWithSources(cfg, serverPath)

	for _, want := range []string{
		"server.yml:2: branding.logo",
		`server.yml:4: "geoip.deny_countries[0]"`,
		`server.yml:5: "geoip.unknown_behavior"`,
		`server.yml:7: "geoip.presets.custom[0]"`,
		`server.yml:11: "security.ip_block.addresses[0].cidr"`,
		`server.yml:14: "seo.meta_tags.Bad-Key"`,
		`server.yml:15: "seo.meta_tags.Bad.Key"`,
		`server.yml:16: "seo.meta_tags.Bad/Key"`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("dynamic semantic validation warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestGeoIPDynamicKeyWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "geoip:\n" +
		"    presets:\n" +
		"      bad/name: [US]\n" +
		"    content_restrictions:\n" +
		"      bad-selector: [\"zipcode:12345\"]\n" +
		"      '#bad': [\"zipcode:12345\"]\n" +
		"      US:\n" +
		"        - invalid-id\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Server.GeoIP.Presets["bad/name"] = []string{"US"}
	cfg.Server.GeoIP.ContentRestrictions["bad-selector"] = []string{"zipcode:12345"}
	cfg.Server.GeoIP.ContentRestrictions["#bad"] = []string{"zipcode:12345"}
	cfg.Server.GeoIP.ContentRestrictions["US"] = []string{"invalid-id"}
	validateConfigWithSources(cfg, serverPath)

	for _, want := range []string{
		`server.yml:3: "geoip.presets.bad/name"`,
		`server.yml:5: "geoip.content_restrictions.bad-selector"`,
		`server.yml:6: "geoip.content_restrictions.#bad"`,
		`server.yml:8: "geoip.content_restrictions.US[0]"`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("GeoIP warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestMetaTagsAreCappedAtTwentyWithSourceWarnings(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	var contents strings.Builder
	contents.WriteString("seo:\n  meta_tags:\n")
	cfg := DefaultConfig()
	for index := 1; index <= 22; index++ {
		name := fmt.Sprintf("tag%02d", index)
		if _, err := fmt.Fprintf(&contents, "      %s: value\n", name); err != nil {
			t.Fatal(err)
		}
		cfg.Server.SEO.MetaTags[name] = "value"
	}
	if err := os.WriteFile(serverPath, []byte(contents.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	validateConfigWithSources(cfg, serverPath)
	if len(cfg.Server.SEO.MetaTags) != 20 {
		t.Fatalf("meta tag count = %d, want 20", len(cfg.Server.SEO.MetaTags))
	}
	for index := 1; index <= 20; index++ {
		name := fmt.Sprintf("tag%02d", index)
		if cfg.Server.SEO.MetaTags[name] != "value" {
			t.Errorf("meta tag %q missing from the deterministic retained set", name)
		}
	}
	for index, line := range map[string]int{"tag21": 24, "tag22": 25} {
		if _, ok := cfg.Server.SEO.MetaTags[index]; ok {
			t.Errorf("meta tag %q exceeds the configured 20-entry limit", index)
		}
		want := fmt.Sprintf("server.yml:%d: \"seo.meta_tags.%s\"", line-1, index)
		if !strings.Contains(output.String(), want) {
			t.Errorf("excess meta tag %q warning lacks source %q: %s", index, want, output.String())
		}
	}
}

func TestSchedulerTaskTimeoutWarningIncludesDottedTaskKeySource(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "scheduler:\n" +
		"  custom.task:\n" +
		"    timeout: invalid\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Server.Scheduler.Tasks["custom.task"] = ScheduledTaskConfig{Timeout: "invalid"}
	validateConfigWithSources(cfg, serverPath)
	if !strings.Contains(output.String(), `server.yml:3: "scheduler.custom.task.timeout"`) {
		t.Fatalf("scheduler timeout warning lacks exact source: %s", output.String())
	}
}

func TestFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "db:\n" +
		"  pool:\n" +
		"    max_open: 0\n" +
		"restore:\n" +
		"    max_files: 0\n" +
		"scheduler:\n" +
		"  ip_block_cleanup:\n" +
		"    schedule: ''\n"
	writeConfigTestFile(t, serverPath, contents)
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	if _, err := LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"server.yml:5: db.pool.max_open",
		"server.yml:7: restore.max_files",
		"server.yml:10: scheduler.ip_block_cleanup.schedule",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("fallback warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestEmptyFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "backup:\n" +
		"  retention:\n" +
		"    max_total_size: ''\n" +
		"compression:\n" +
		"    types: []\n" +
		"seo:\n" +
		"    opengraph:\n" +
		"      type: ''\n"
	contents += "scheduler:\n  ip_block_cleanup:\n    schedule: ''\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Backup.Retention.MaxTotalSize = ""
	cfg.Server.Scheduler.Tasks["ip_block_cleanup"] = ScheduledTaskConfig{Enabled: true}
	cfg.Server.Compression.Types = nil
	cfg.Server.SEO.OpenGraph.Type = ""
	validateConfigWithSources(cfg, serverPath)
	for _, want := range []string{
		"server.yml:3: backup.retention.max_total_size",
		"server.yml:11: scheduler.ip_block_cleanup.schedule",
		"server.yml:5: compression.types",
		"server.yml:8: seo.opengraph.type",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("empty fallback warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestCacheFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "db:\n" +
		"  cache:\n" +
		"    type: invalid\n" +
		"    host: ''\n" +
		"    port: 70000\n" +
		"    db: -1\n" +
		"    pool_size: 0\n" +
		"    timeout: invalid\n" +
		"    key_prefix: ''\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg := DefaultConfig()
	cfg.Server.Cache.Host = ""
	cfg.Server.Cache.Port = 70000
	cfg.Server.Cache.DB = -1
	cfg.Server.Cache.PoolSize = 0
	cfg.Server.Cache.Timeout = "invalid"
	cfg.Server.Cache.Type = "invalid"
	cfg.Server.Cache.Prefix = ""
	validateConfigWithSources(cfg, serverPath)
	for _, want := range []string{
		`server.yml:3: "db.cache.type"`,
		`server.yml:4: "db.cache.host"`,
		`server.yml:5: "db.cache.port"`,
		`server.yml:6: "db.cache.db"`,
		`server.yml:7: "db.cache.pool_size"`,
		`server.yml:8: "db.cache.timeout"`,
		`server.yml:9: "db.cache.key_prefix"`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("cache fallback warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestLoadFileCacheFallbackWarningsIncludeSourceLocation(t *testing.T) {
	for _, test := range []struct {
		name     string
		cache    string
		wantKeys []string
	}{
		{
			name: "individual connection fields",
			cache: "type: invalid\n" +
				"host: ''\n" +
				"port: 70000\n" +
				"db: -1\n" +
				"pool_size: 0\n" +
				"timeout: invalid\n" +
				"key_prefix: ''\n",
			wantKeys: []string{
				"db.cache.type", "db.cache.host", "db.cache.port", "db.cache.db",
				"db.cache.pool_size", "db.cache.timeout", "db.cache.key_prefix",
			},
		},
		{
			name: "pool settings still validate with URL",
			cache: "type: redis\n" +
				"url: redis://cache.example.test/0\n" +
				"pool_size: 0\n",
			wantKeys: []string{"db.cache.pool_size"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			serverPath := filepath.Join(directory, "server.yml")
			contents := "server:\n  port: '8080'\ndb:\n  cache:\n    " + strings.ReplaceAll(strings.TrimSuffix(test.cache, "\n"), "\n", "\n    ") + "\n"
			writeConfigTestFile(t, serverPath, contents)
			var output bytes.Buffer
			previousWriter := log.Writer()
			previousFlags := log.Flags()
			previousPrefix := log.Prefix()
			log.SetOutput(&output)
			log.SetFlags(0)
			log.SetPrefix("")
			t.Cleanup(func() {
				log.SetOutput(previousWriter)
				log.SetFlags(previousFlags)
				log.SetPrefix(previousPrefix)
			})

			if _, err := LoadFile(serverPath); err != nil {
				t.Fatal(err)
			}
			warning := output.String()
			for _, key := range test.wantKeys {
				located := false
				for _, line := range strings.Split(warning, "\n") {
					if strings.Contains(line, key) && strings.Contains(line, " in ") && strings.Contains(line, ".yml:") {
						located = true
						break
					}
				}
				if !located {
					t.Errorf("LoadFile warning lacks provenance for %s: %s", key, warning)
				}
			}
		})
	}
}

func TestLoadFileSMTPPortWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "notify:\n  email:\n    smtp:\n      port: invalid\n")
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	if _, err := LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "in server.yml:6:") || !strings.Contains(output.String(), "notify.email.smtp.port") {
		t.Fatalf("SMTP port warning lacks effective source provenance: %s", output.String())
	}
}

func TestInvalidRateLimitRequestCountUsesDefaultWithSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "limit:\n  rate:\n    read:\n      requests: 0\n")
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	warning := output.String()
	if !strings.Contains(warning, `server.yml:6: "limit.rate.read.requests"`) || !strings.Contains(warning, "using default") {
		t.Fatalf("rate-limit warning lacks exact source/default information: %s", warning)
	}
	if cfg.Server.RateLimit.Read.Requests != DefaultConfig().Server.RateLimit.Read.Requests {
		t.Fatalf("rate-limit request count = %d, want default %d", cfg.Server.RateLimit.Read.Requests, DefaultConfig().Server.RateLimit.Read.Requests)
	}
}
