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
	contents := "server:\n  security:\n    blocklists:\n      action: invalid\n    allowlist:\n      - cidr: invalid-network\n"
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
	cfg.Server.Security.Blocklists.Action = "invalid"
	cfg.Server.Security.Allowlist = []AllowlistEntry{{CIDR: "invalid-network"}}
	validateConfigWithSources(cfg, serverPath)

	warning := output.String()
	for _, want := range []string{
		"server.yml:4: server.security.blocklists.action",
		"server.yml:6: server.security.allowlist[0].cidr",
	} {
		if !strings.Contains(warning, want) {
			t.Fatalf("semantic validation warning lacks %q: %s", want, warning)
		}
	}
}

func TestAllowlistEntryWithNonTextDescriptionIsSkippedWithOneSourceWarning(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "server: {}\n")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `server:
  security:
    allowlist:
      - cidr: 192.0.2.1
        description: valid first
      - cidr: 192.0.2.2
        description: 42
      - cidr: 192.0.2.3
        description: valid last
    blocked_ips:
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
		t.Fatalf("allowlist retained malformed entry or lost valid neighbors: %#v", cfg.Server.Security.Allowlist)
	}
	if len(cfg.Server.Security.BlockedIPs) != 2 || cfg.Server.Security.BlockedIPs[0].CIDR != "198.51.100.1/32" || cfg.Server.Security.BlockedIPs[1].CIDR != "198.51.100.3/32" {
		t.Fatalf("blocked IP list retained malformed entry or lost valid neighbors: %#v", cfg.Server.Security.BlockedIPs)
	}
	warning := output.String()
	for _, want := range []string{`security.yml:7: "server.security.allowlist[1].description"`, `security.yml:14: "server.security.blocked_ips[1].description"`} {
		if strings.Count(warning, want) != 1 {
			t.Errorf("malformed entry warning should identify only its field and source %q: %s", want, warning)
		}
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
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `server:
  security:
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
		`security.yml:5: "server.security.allowlist[1].cidr"`,
		`security.yml:6: "server.security.allowlist[2].cidr"`,
		`security.yml:7: "server.security.allowlist[3]"`,
	} {
		if strings.Count(warning, want) != 1 {
			t.Errorf("malformed entry warning should identify exactly one source %q: %s", want, warning)
		}
	}
	if strings.Count(warning, "server.security.allowlist[") != 3 {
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
	writeConfigTestFile(t, filepath.Join(dropinDir, "security.yml"), `server:
  security:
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
	writeConfigTestFile(t, serverPath, "server:\n  scheduler:\n    tasks:\n      ip_block_cleanup:\n        enabled: false\n")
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
	for _, want := range []string{"server.yml:5:", "server.scheduler.tasks.ip_block_cleanup.enabled", "cannot be disabled"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("required task warning lacks %q: %s", want, output.String())
		}
	}
}

func TestDynamicSemanticValidationWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  branding:\n" +
		"    logo: javascript:alert(1)\n" +
		"  geoip:\n" +
		"    deny_countries: [USA]\n" +
		"    unknown_behavior: invalid\n" +
		"    presets:\n" +
		"      custom: [USA]\n" +
		"  security:\n" +
		"    blocked_ips:\n" +
		"      - cidr: invalid-network\n" +
		"  seo:\n" +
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
	cfg.Server.Security.BlockedIPs = []AllowlistEntry{{CIDR: "invalid-network"}}
	cfg.Server.SEO.MetaTags["Bad-Key"] = "value"
	cfg.Server.SEO.MetaTags["Bad.Key"] = "value"
	cfg.Server.SEO.MetaTags["Bad/Key"] = "value"
	validateConfigWithSources(cfg, serverPath)

	for _, want := range []string{
		"server.yml:3: server.branding.logo",
		"server.yml:5: server.geoip.deny_countries[0]",
		"server.yml:6: server.geoip.unknown_behavior",
		"server.yml:8: server.geoip.presets.custom[0]",
		"server.yml:11: server.security.blocked_ips[0].cidr",
		`server.yml:14: "server.seo.meta_tags.Bad-Key"`,
		`server.yml:15: "server.seo.meta_tags.Bad.Key"`,
		`server.yml:16: "server.seo.meta_tags.Bad/Key"`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("dynamic semantic validation warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestGeoIPDynamicKeyWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  geoip:\n" +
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
		`server.yml:4: "server.geoip.presets.bad/name"`,
		`server.yml:6: "server.geoip.content_restrictions.bad-selector"`,
		`server.yml:7: "server.geoip.content_restrictions.#bad"`,
		`server.yml:9: "server.geoip.content_restrictions.US[0]"`,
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
	contents.WriteString("server:\n  seo:\n    meta_tags:\n")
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
		want := fmt.Sprintf("server.yml:%d: \"server.seo.meta_tags.%s\"", line, index)
		if !strings.Contains(output.String(), want) {
			t.Errorf("excess meta tag %q warning lacks source %q: %s", index, want, output.String())
		}
	}
}

func TestSchedulerTaskTimeoutWarningIncludesDottedTaskKeySource(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  scheduler:\n" +
		"    tasks:\n" +
		"      custom.task:\n" +
		"        timeout: invalid\n"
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
	if !strings.Contains(output.String(), `server.yml:5: "server.scheduler.tasks.custom.task.timeout"`) {
		t.Fatalf("scheduler timeout warning lacks exact source: %s", output.String())
	}
}

func TestFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  database:\n" +
		"    pool:\n" +
		"      max_open: 0\n" +
		"    cache:\n" +
		"      sync_interval: invalid\n" +
		"  restore:\n" +
		"    max_files: 0\n" +
		"  scheduler:\n" +
		"    catch_up_window: 0s\n" +
		"  notifications:\n" +
		"    database_error:\n" +
		"      repeat: invalid\n" +
		"  cors:\n" +
		"    max_age: -1\n"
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

	if _, err := LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"server.yml:4: server.database.pool.max_open",
		"server.yml:6: server.database.cache.sync_interval",
		"server.yml:8: server.restore.max_files",
		"server.yml:10: server.scheduler.catch_up_window",
		"server.yml:13: server.notifications.database_error.repeat",
		"server.yml:15: server.cors.max_age",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("fallback warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestEmptyFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  backup:\n" +
		"    retention:\n" +
		"      max_total_size: ''\n" +
		"  scheduler:\n" +
		"    tasks:\n" +
		"      ip_block_cleanup:\n" +
		"        schedule: ''\n" +
		"  compression:\n" +
		"    types: []\n" +
		"  tor:\n" +
		"    max_monthly_bandwidth: ''\n" +
		"  seo:\n" +
		"    opengraph:\n" +
		"      type: ''\n"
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
	cfg.Server.Backup.Retention.MaxTotalSize = ""
	cfg.Server.Scheduler.Tasks["ip_block_cleanup"] = ScheduledTaskConfig{Enabled: true}
	cfg.Server.Compression.Types = nil
	cfg.Server.Tor.MaxMonthlyBandwidth = ""
	cfg.Server.SEO.OpenGraph.Type = ""
	validateConfigWithSources(cfg, serverPath)
	for _, want := range []string{
		"server.yml:4: server.backup.retention.max_total_size",
		"server.yml:8: server.scheduler.tasks.ip_block_cleanup.schedule",
		"server.yml:10: server.compression.types",
		"server.yml:12: server.tor.max_monthly_bandwidth",
		"server.yml:15: server.seo.opengraph.type",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("empty fallback warning lacks source %q: %s", want, output.String())
		}
	}
}

func TestCacheFallbackWarningsIncludeSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	contents := "server:\n" +
		"  cache:\n" +
		"    host: ''\n" +
		"    port: 70000\n" +
		"    db: -1\n" +
		"    pool_size: 0\n" +
		"    min_idle: 99\n" +
		"    timeout: invalid\n" +
		"    ttl: invalid\n" +
		"    prefix: ''\n"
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
	cfg.Server.Cache.MinIdle = 99
	cfg.Server.Cache.Timeout = "invalid"
	cfg.Server.Cache.TTL = "invalid"
	cfg.Server.Cache.Prefix = ""
	validateConfigWithSources(cfg, serverPath)
	for _, want := range []string{
		"server.yml:3: server.cache.host",
		"server.yml:4: server.cache.port",
		"server.yml:5: server.cache.db",
		"server.yml:6: server.cache.pool_size",
		"server.yml:7: server.cache.min_idle",
		"server.yml:8: server.cache.timeout",
		"server.yml:9: server.cache.ttl",
		"server.yml:10: server.cache.prefix",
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
				"min_idle: 99\n" +
				"timeout: invalid\n" +
				"ttl: invalid\n" +
				"prefix: ''\n",
			wantKeys: []string{
				"server.cache.type", "server.cache.host", "server.cache.port", "server.cache.db",
				"server.cache.pool_size", "server.cache.min_idle", "server.cache.timeout",
				"server.cache.ttl", "server.cache.prefix",
			},
		},
		{
			name: "pool settings still validate with URL",
			cache: "type: redis\n" +
				"url: redis://cache.example.test/0\n" +
				"pool_size: 0\n" +
				"min_idle: 99\n",
			wantKeys: []string{"server.cache.pool_size", "server.cache.min_idle"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			serverPath := filepath.Join(directory, "server.yml")
			contents := "server:\n  port: '8080'\n  cache:\n    " + strings.ReplaceAll(strings.TrimSuffix(test.cache, "\n"), "\n", "\n    ") + "\n"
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
	writeConfigTestFile(t, serverPath, "server:\n  notifications:\n    email:\n      smtp:\n        port: invalid\n")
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
	if !strings.Contains(output.String(), "in server.yml:") || !strings.Contains(output.String(), "server.notifications.email.smtp.port") {
		t.Fatalf("SMTP port warning lacks effective source provenance: %s", output.String())
	}
}

func TestRateLimitWindowAboveSpecRangeUsesDefaultWithSourceLocation(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "server:\n  rate_limit:\n    read:\n      window: 86401\n")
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
	if cfg.Server.RateLimit.Read.Window != DefaultConfig().Server.RateLimit.Read.Window {
		t.Fatalf("rate-limit window = %d, want default %d", cfg.Server.RateLimit.Read.Window, DefaultConfig().Server.RateLimit.Read.Window)
	}
	warning := output.String()
	if !strings.Contains(warning, "server.yml:4: server.rate_limit.read.window") || !strings.Contains(warning, "using default") {
		t.Fatalf("rate-limit warning lacks exact source/default information: %s", warning)
	}
	if strings.Contains(warning, "limiting to 86400") {
		t.Fatalf("out-of-range window was clamped instead of defaulted: %s", warning)
	}
}
