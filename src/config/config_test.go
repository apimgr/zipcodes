package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidImageReferenceEnforcesDecodedDataURILimitAndMediaType(t *testing.T) {
	max := make([]byte, maxBrandingDataURIBytes)
	tooLarge := make([]byte, maxBrandingDataURIBytes+1)
	for _, test := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "maximum decoded size", value: "data:image/png;base64," + base64.StdEncoding.EncodeToString(max), want: true},
		{name: "over maximum decoded size", value: "data:image/png;base64," + base64.StdEncoding.EncodeToString(tooLarge), want: false},
		{name: "unsupported icon alias", value: "data:image/vnd.microsoft.icon;base64," + base64.StdEncoding.EncodeToString([]byte("icon")), want: false},
		{name: "unsupported media type", value: "data:image/gif;base64," + base64.StdEncoding.EncodeToString([]byte("image")), want: false},
		{name: "invalid base64", value: "data:image/png;base64,%%%", want: false},
		{name: "missing base64 marker", value: "data:image/png,abc", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := validImageReference(test.value); got != test.want {
				t.Fatalf("validImageReference() = %t, want %t", got, test.want)
			}
		})
	}
}
func TestRestoreLimitsMatchOperatorRecoveryContract(t *testing.T) {
	defaults := DefaultConfig().Server.Restore
	if defaults.MaxArchiveSize != "20GB" || defaults.MaxExpandedSize != "50GB" || defaults.MaxFiles != 1000000 || defaults.MaxPathLength != 4096 {
		t.Fatalf("restore defaults = %#v", defaults)
	}
	cfg := DefaultConfig()
	cfg.Server.Restore.MaxFiles = 0
	cfg.Server.Restore.MaxPathLength = 0
	validateConfig(cfg)
	if cfg.Server.Restore.MaxFiles != defaults.MaxFiles || cfg.Server.Restore.MaxPathLength != defaults.MaxPathLength {
		t.Fatalf("invalid restore limits did not reset to defaults: %#v", cfg.Server.Restore)
	}
}

func TestDefaultNVDConfigUsesFeedURLWithoutAPIKey(t *testing.T) {
	defaults := DefaultConfig().Data.NVD
	if defaults.URL != "https://nvd.nist.gov/feeds/json/cve/2.0" {
		t.Fatalf("default NVD URL = %q, want NVD JSON feed base", defaults.URL)
	}
	for _, removedField := range []string{"APIKey", "FilterByCPE", "Source"} {
		if _, ok := reflect.TypeOf(defaults).FieldByName(removedField); ok {
			t.Errorf("NVD config still exposes retired field %s", removedField)
		}
	}
	trivy := DefaultConfig().Data.Trivy
	if trivy.URL != "ghcr.io/aquasecurity/trivy-db:2" {
		t.Fatalf("default Trivy URL = %q, want schema-2 OCI reference", trivy.URL)
	}
	if _, ok := reflect.TypeOf(trivy).FieldByName("Source"); ok {
		t.Fatal("Trivy config still exposes the retired source field")
	}
}

func TestSecurityDataDirectoryIsNotConfigurable(t *testing.T) {
	if _, ok := reflect.TypeOf(DataConfig{}).FieldByName("SecurityDir"); ok {
		t.Fatal("DataConfig still exposes the retired security_dir setting")
	}
	data, err := yaml.Marshal(DefaultConfig().Data)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("security_dir:")) {
		t.Fatalf("default security data directory is serialized as configuration: %s", data)
	}
}

func TestResolveBrandingTextUsesConfiguredLanguageFallbackOrder(t *testing.T) {
	values := map[string]string{"de": "Deutsch", "fr": "Francais"}
	for _, test := range []struct {
		name        string
		requested   string
		defaultLang string
		want        string
	}{
		{name: "requested language", requested: "fr", defaultLang: "de", want: "Francais"},
		{name: "configured default", requested: "it", defaultLang: "de", want: "Deutsch"},
		{name: "first available map entry", requested: "it", defaultLang: "it", want: "Deutsch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolveBrandingText(values, test.requested, test.defaultLang); got != test.want {
				t.Fatalf("resolved branding text = %q, want %q", got, test.want)
			}
		})
	}
	if got := ResolveBrandingText(map[string]string{"fr": "Francais", "en": "English"}, "it", "de"); got != "English" {
		t.Fatalf("English fallback = %q, want English", got)
	}
	if got := ResolveBrandingText("One string", "de", "fr"); got != "One string" {
		t.Fatalf("scalar branding text = %q", got)
	}
}

func TestPrivacyRetentionDefaultsMatchContract(t *testing.T) {
	retention := DefaultConfig().Server.Privacy.Retention
	if retention.Period != "" || !retention.ExportAvailable || !retention.DeletionAvailable {
		t.Fatalf("privacy retention defaults = %#v, want built-in period and enabled export/deletion", retention)
	}
}

func TestDatabaseErrorNotificationEnableSwitchIsInDefaultSchema(t *testing.T) {
	if !DefaultConfig().Server.Notifications.DatabaseError.Enabled {
		t.Fatal("database_error notifications should default to enabled")
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte("notify:\n  database_error:\n    enabled: false\n"), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Notifications.DatabaseError.Enabled {
		t.Fatal("database_error.enabled=false was not retained")
	}
}

func TestServerOutputEmojiSettingIsOptionalAndPreserved(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "true", want: true},
		{value: "false", want: false},
	} {
		directory := t.TempDir()
		path := filepath.Join(directory, "server.yml")
		if err := os.WriteFile(path, []byte("server:\n  spec_version: \""+SpecVersion+"\"\nterminal:\n  emoji: "+test.value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Output == nil || cfg.Output.Emoji == nil || *cfg.Output.Emoji != test.want {
			t.Fatalf("output.emoji from %q = %#v, want %t", test.value, cfg.Output, test.want)
		}
	}
	if cfg := DefaultConfig(); cfg.Output != nil {
		t.Fatalf("default output settings = %#v, want unset", cfg.Output)
	}
}

func TestServerOutputColorSettingIsOptionalAndValidated(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
	}{
		{value: "yes", want: "yes"},
		{value: "no", want: "no"},
		{value: "on", want: "on"},
		{value: "off", want: "off"},
		{value: "enabled", want: "enabled"},
		{value: "disabled", want: "disabled"},
		{value: "auto", want: "auto"},
		{value: "invalid", want: "auto"},
	} {
		directory := t.TempDir()
		path := filepath.Join(directory, "server.yml")
		if err := os.WriteFile(path, []byte("server:\n  spec_version: \""+SpecVersion+"\"\nterminal:\n  color: "+test.value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Output == nil || cfg.Output.Color != test.want {
			t.Fatalf("output.color from %q = %#v, want %q", test.value, cfg.Output, test.want)
		}
	}
}

func TestPrivacyRetentionAcceptsLocalizedLanguageMap(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte("privacy:\n  retention:\n    period:\n      es: texto español\n      default: default text\n"), cfg); err != nil {
		t.Fatal(err)
	}
	translations, ok := cfg.Server.Privacy.Retention.Period.(map[string]interface{})
	if !ok || translations["es"] != "texto español" || translations["default"] != "default text" {
		t.Fatalf("localized retention period = %#v", cfg.Server.Privacy.Retention.Period)
	}
}

func TestInternationalizationDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig().Server.I18N
	if defaults.DefaultLanguage != "en" || !reflect.DeepEqual(defaults.AvailableLanguages, []string{"en", "es", "fr", "de", "it", "ar"}) {
		t.Fatalf("i18n defaults = %#v", defaults)
	}
	cfg := DefaultConfig()
	cfg.Server.I18N = InternationalizationConfig{
		DefaultLanguage:    "FR-ca",
		AvailableLanguages: []string{"es-MX", "fr", "fr", "invalid"},
	}
	validateConfig(cfg)
	if cfg.Server.I18N.DefaultLanguage != "fr" || !reflect.DeepEqual(cfg.Server.I18N.AvailableLanguages, []string{"es", "fr"}) {
		t.Fatalf("normalized i18n configuration = %#v", cfg.Server.I18N)
	}
	if cfg2 := DefaultConfig(); func() bool {
		cfg2.Server.I18N = InternationalizationConfig{DefaultLanguage: "ar", AvailableLanguages: []string{"es"}}
		validateConfig(cfg2)
		return cfg2.Server.I18N.DefaultLanguage != "en"
	}() {
		t.Fatal("unavailable default language was not reset to English")
	}
}

func TestCreateDefaultConfigFileIsExclusiveAndWritesOnlyServerConfig(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	created, err := CreateDefaultConfigFile(path)
	if err != nil || !created {
		t.Fatalf("create default config = %t, %v", created, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("server.yml mode = %o, want 600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(directory, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("setup created server.d: stat error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, "secrets.yml")); !os.IsNotExist(err) {
		t.Fatalf("setup created secrets.yml: stat error = %v", err)
	}
	if err := os.WriteFile(path, []byte("operator-owned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	created, err = CreateDefaultConfigFile(path)
	if err != nil || created {
		t.Fatalf("second create = %t, %v; want existing file untouched", created, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "operator-owned\n" {
		t.Fatalf("existing config = %q, %v", data, err)
	}
}

func TestGeoIPBehaviorDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig()
	if defaults.Server.GeoIP.UnknownBehavior != "allow" || defaults.Server.GeoIP.TorBehavior != "allow" {
		t.Fatalf("GeoIP behaviors default to unknown=%q tor=%q, want allow/allow", defaults.Server.GeoIP.UnknownBehavior, defaults.Server.GeoIP.TorBehavior)
	}
	cfg := DefaultConfig()
	cfg.Server.GeoIP.UnknownBehavior = "block"
	cfg.Server.GeoIP.TorBehavior = "DENY"
	validateConfig(cfg)
	if cfg.Server.GeoIP.UnknownBehavior != "allow" || cfg.Server.GeoIP.TorBehavior != "deny" {
		t.Fatalf("invalid GeoIP behavior fallback = unknown:%q tor:%q", cfg.Server.GeoIP.UnknownBehavior, cfg.Server.GeoIP.TorBehavior)
	}
}

func TestGeoIPContentRestrictionsValidateDeclaredZIPIDs(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.GeoIP.ContentRestrictions = map[string][]string{
		"us":       {"zipcode:90210", "zipcode:bad", "unknown:1", "zipcode:90210"},
		"UNKNOWN":  {"zipcode:10001"},
		"bad-code": {"zipcode:10002"},
	}
	validateConfig(cfg)
	want := map[string][]string{"US": {"zipcode:90210"}, "UNKNOWN": {"zipcode:10001"}}
	if !reflect.DeepEqual(cfg.Server.GeoIP.ContentRestrictions, want) {
		t.Fatalf("normalized content restrictions = %#v, want %#v", cfg.Server.GeoIP.ContentRestrictions, want)
	}
}

func TestEnsureContactWebhookSecrets(t *testing.T) {
	secrets := SecretsConfig{}
	contacts := ServerContactConfig{Admin: ContactRoleConfig{Webhooks: map[string]string{"generic": "https://hooks.example.test/one"}}, Abuse: ContactRoleConfig{Webhooks: map[string]string{"slack": "https://hooks.example.test/two", "unused": ""}}}
	changed, err := ensureContactWebhookSecrets(&secrets, contacts)
	if err != nil || !changed {
		t.Fatalf("ensure webhook secrets changed=%t err=%v", changed, err)
	}
	adminSecret := secrets.Server.Contact.Admin.Webhooks["generic_secret"]
	abuseSecret := secrets.Server.Contact.Abuse.Webhooks["slack_secret"]
	if decoded, err := hex.DecodeString(adminSecret); err != nil || len(decoded) != 32 {
		t.Fatalf("admin webhook secret is not 32 random bytes: %q, err=%v", adminSecret, err)
	}
	if decoded, err := hex.DecodeString(abuseSecret); err != nil || len(decoded) != 32 {
		t.Fatalf("abuse webhook secret is not 32 random bytes: %q, err=%v", abuseSecret, err)
	}
	changed, err = ensureContactWebhookSecrets(&secrets, contacts)
	if err != nil || changed || secrets.Server.Contact.Admin.Webhooks["generic_secret"] != adminSecret {
		t.Fatalf("existing secret changed=%t err=%v", changed, err)
	}
}

func TestCanonicalLogConfiguration(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`logging:
  level: debug
  access_log:
    format: json
    rotate: never
  audit_log:
    enabled: false
    format: json
    group: audit-readers
`), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Logs.Level != "debug" || cfg.Server.Logs.Access.Format != "json" || cfg.Server.Logs.Access.Rotate != "never" {
		t.Fatalf("logs config was not decoded: %+v", cfg.Server.Logs)
	}
	if cfg.Server.Logs.Audit.Enabled {
		t.Fatal("explicit audit disable was ignored")
	}
	if cfg.Server.Logs.Audit.Group != "audit-readers" {
		t.Fatalf("audit group = %q", cfg.Server.Logs.Audit.Group)
	}
	encoded, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(encoded, &root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root["logging"]; !ok {
		t.Fatal("default YAML does not expose top-level logging configuration")
	}
	server, _ := root["server"].(map[string]any)
	if _, ok := server["logging"]; ok {
		t.Fatal("default YAML still exposes server.logging")
	}
	if _, ok := server["scheduler"]; ok {
		t.Fatal("default YAML still exposes server.scheduler")
	}
	scheduler, _ := root["scheduler"].(map[string]any)
	if _, ok := scheduler["tasks"]; ok {
		t.Fatal("default YAML still nests scheduler tasks under tasks")
	}
	if _, ok := scheduler["geoip_update"]; !ok {
		t.Fatal("default YAML is missing the top-level scheduler task keys")
	}
}

func TestCanonicalRootSectionsPopulateRuntimeConfiguration(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`server:
  base_path: /zipcodes
  pid_file: false
ssl:
  enabled: true
security:
  allowlist:
    - cidr: 192.0.2.0/24
branding:
  title: Root branding
contact:
  general:
    email: help@example.test
    webhooks_generic: https://hooks.example.test/notify
web:
  cors: "fqdn,remote,https://app.example.test"
`), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BaseURL != "/zipcodes" || cfg.Server.PIDFile || !cfg.Server.SSL.Enabled {
		t.Fatalf("root server/TLS settings = %#v / %#v", cfg.Server, cfg.Server.SSL)
	}
	if cfg.Server.Branding.Title != "Root branding" || cfg.Server.Contact.General.Email != "help@example.test" {
		t.Fatalf("root branding/contact settings = %#v / %#v", cfg.Server.Branding, cfg.Server.Contact)
	}
	if got := cfg.Server.Contact.General.Webhooks["generic"]; got != "https://hooks.example.test/notify" {
		t.Fatalf("flattened webhook = %q", got)
	}
	if got := cfg.Server.CORS.AllowedOrigins; !reflect.DeepEqual(got, []string{"fqdn", "remote", "https://app.example.test"}) {
		t.Fatalf("CORS origins = %#v", got)
	}
}

func TestCanonicalSchedulerKeysBridgeToRuntime(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`scheduler:
  timezone: UTC
  catch_up_window: 2h
  geoip_update:
    enabled: false
    schedule: "0 4 * * 0"
    retry_on_fail: true
    retry_delay: 30m
`), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Scheduler.Timezone != "UTC" || cfg.Server.Scheduler.CatchUpWindow != "2h" || cfg.Server.Scheduler.Tasks["geoip_update"].Enabled || cfg.Server.Scheduler.Tasks["geoip_update"].Schedule != "0 4 * * 0" {
		t.Fatalf("canonical scheduler config was not bridged to runtime: %#v", cfg.Server.Scheduler)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(encoded, &root); err != nil {
		t.Fatal(err)
	}
	scheduler, _ := root["scheduler"].(map[string]any)
	if _, ok := scheduler["tasks"]; ok {
		t.Fatalf("canonical scheduler tasks were serialized under tasks: %#v", scheduler)
	}
	if task, ok := scheduler["geoip_update"].(map[string]any); !ok || task["enabled"] != false || task["schedule"] != "0 4 * * 0" {
		t.Fatalf("canonical scheduler task was not serialized: %#v", scheduler["geoip_update"])
	}
}

func TestLoadFileRandomizesAndPersistsExternalUpdateSchedules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values, err := decodeYAMLMap(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range randomizedScheduleDefaults {
		task := cfg.Server.Scheduler.Tasks[definition.task]
		if task.Schedule == definition.defaultValue {
			t.Fatalf("%s kept its static schedule default %q", definition.task, task.Schedule)
		}
		fields := strings.Fields(task.Schedule)
		if len(fields) != 5 {
			t.Fatalf("%s schedule %q is not a five-field cron expression", definition.task, task.Schedule)
		}
		minute, minuteErr := strconv.Atoi(fields[0])
		hour, hourErr := strconv.Atoi(fields[1])
		if minuteErr != nil || hourErr != nil || minute < 0 || minute > 59 || hour < 3 || hour > 5 {
			t.Fatalf("%s schedule %q is outside 03:00–05:59", definition.task, task.Schedule)
		}
		wantWeekday := "*"
		if definition.weekdayOnly {
			wantWeekday = "0"
		}
		if fields[2] != "*" || fields[3] != "*" || fields[4] != wantWeekday {
			t.Fatalf("%s schedule %q has wrong cadence", definition.task, task.Schedule)
		}
		stored, exists := getPath(values, []string{"scheduler", definition.task, "schedule"})
		if !exists || stored != task.Schedule {
			t.Fatalf("%s schedule persisted as %#v, runtime uses %q", definition.task, stored, task.Schedule)
		}
	}
	reloaded, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range randomizedScheduleDefaults {
		if got, want := reloaded.Server.Scheduler.Tasks[definition.task].Schedule, cfg.Server.Scheduler.Tasks[definition.task].Schedule; got != want {
			t.Fatalf("%s schedule changed across reload: got %q, want %q", definition.task, got, want)
		}
	}
}

func TestLoadFilePersistsRandomizedSchedulesWhenSecretsAreUnavailable(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	secretsPath := filepath.Join(directory, "secrets.yml")
	if err := os.WriteFile(path, []byte("server:\n  spec_version: \""+SpecVersion+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const malformedSecrets = "server: [\n"
	if err := os.WriteFile(secretsPath, []byte(malformedSecrets), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	serverData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values, err := decodeYAMLMap(serverData)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range randomizedScheduleDefaults {
		schedule := cfg.Server.Scheduler.Tasks[definition.task].Schedule
		stored, exists := getPath(values, []string{"scheduler", definition.task, "schedule"})
		if !exists || stored != schedule || schedule == definition.defaultValue {
			t.Fatalf("%s schedule was not randomized and persisted with unavailable secrets: runtime=%q stored=%#v", definition.task, schedule, stored)
		}
	}
	secretsData, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(secretsData) != malformedSecrets {
		t.Fatalf("unparseable secrets file was changed: %q", secretsData)
	}
}

func TestRandomizedScheduleMinuteOfDayCoversFullWindow(t *testing.T) {
	for index := 0; index < 180; index++ {
		minuteOfDay := randomizedScheduleMinuteOfDay(index)
		if minuteOfDay < 180 || minuteOfDay > 359 {
			t.Fatalf("randomized minute index %d produced out-of-window minute %d", index, minuteOfDay)
		}
		if minuteOfDay != 180+index {
			t.Fatalf("randomized minute index %d produced duplicate or missing minute %d", index, minuteOfDay)
		}
	}
}

func TestLoadFilePreservesExplicitScheduleMatchingPreviousDefault(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	dropInDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, path, "server:\n  spec_version: \""+SpecVersion+"\"\nscheduler:\n  geoip_update:\n    schedule: '11 2 * * 0'\n  blocklist_update:\n    schedule: '15 4 * * *'\n")
	dropInPath := filepath.Join(dropInDir, "10-schedule.yml")
	if err := os.WriteFile(dropInPath, []byte("scheduler:\n  geoip_update:\n    schedule: '0 3 * * 0'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.Scheduler.Tasks["geoip_update"].Schedule; got != "0 3 * * 0" {
		t.Fatalf("explicit schedule matching an earlier default changed to %q", got)
	}
	base, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "11 2 * * 0") {
		t.Fatal("randomized schedule overwrote the lower-precedence base value")
	}
	dropIn, err := os.ReadFile(dropInPath)
	if err != nil {
		t.Fatal(err)
	}
	dropInValues, err := decodeYAMLMap(dropIn)
	if err != nil {
		t.Fatal(err)
	}
	persistedSchedule, exists := getPath(dropInValues, []string{"scheduler", "geoip_update", "schedule"})
	if !exists || persistedSchedule != "0 3 * * 0" {
		t.Fatalf("drop-in schedule was changed: %s", dropIn)
	}
	if got := cfg.Server.Scheduler.Tasks["blocklist_update"].Schedule; got != "15 4 * * *" {
		t.Fatalf("operator schedule changed: %q", got)
	}
}

func TestCanonicalEmailEventListUsesSpecNames(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`notify:
  email:
    events: [backup_failed, ip_blocked]
`), cfg); err != nil {
		t.Fatalf("unmarshal canonical email event list: %v", err)
	}
	want := []string{"backup_failed", "ip_blocked"}
	if !reflect.DeepEqual(cfg.Server.Notifications.Email.Events, want) {
		t.Fatalf("email event list = %#v, want %#v", cfg.Server.Notifications.Email.Events, want)
	}
}

func TestEmailEventListDefaultsMatchSpec(t *testing.T) {
	want := []string{
		"backup_failed", "ssl_expiring", "ssl_renewal_failed", "security_alert",
		"scheduler_error", "update_installed", "update_failed", "update_staged",
		"maintenance_entered", "maintenance_recovered",
	}
	if got := DefaultConfig().Server.Notifications.Email.Events; !reflect.DeepEqual(got, want) {
		t.Fatalf("default email event list = %#v, want %#v", got, want)
	}
}

func TestEmptyOrInvalidEmailEventListUsesLowerPrecedence(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
	}{
		{name: "empty list is missing", value: "[]"},
		{name: "all invalid entries are missing", value: "[retired_event]"},
		{name: "wrong container type is missing", value: "retired_event"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			serverPath := filepath.Join(directory, "server.yml")
			writeConfigTestFile(t, serverPath, "notify:\n  email:\n    events: [security_alert]\n")
			dropInDir := filepath.Join(directory, "server.d")
			if err := os.MkdirAll(dropInDir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeConfigTestFile(t, filepath.Join(dropInDir, "notifications.yml"), "notify:\n  email:\n    events: "+test.value+"\n")
			cfg, err := LoadFile(serverPath)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"security_alert"}; !reflect.DeepEqual(cfg.Server.Notifications.Email.Events, want) {
				t.Fatalf("effective email event list = %#v, want lower-precedence list %#v", cfg.Server.Notifications.Email.Events, want)
			}
		})
	}
}

func TestEmptyEmailEventListUsesBuiltInDefault(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "notify:\n  email:\n    events: []\n")
	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := DefaultConfig().Server.Notifications.Email.Events; !reflect.DeepEqual(cfg.Server.Notifications.Email.Events, want) {
		t.Fatalf("empty email event list = %#v, want built-in default %#v", cfg.Server.Notifications.Email.Events, want)
	}
}

func TestRetiredEmailEventMapIsNotMigrated(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, serverPath, "notify:\n  email:\n    events:\n      security_alert: false\n      backup_failed: true\n")
	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := DefaultConfig().Server.Notifications.Email.Events; !reflect.DeepEqual(cfg.Server.Notifications.Email.Events, want) {
		t.Fatalf("retired email event map was migrated: got %#v, want current default %#v", cfg.Server.Notifications.Email.Events, want)
	}
}

func TestCanonicalNotifyKeysBridgeToRuntime(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`notify:
  webui:
    position: bottom-left
    duration: 4
  email:
    smtp:
      host: mail.example.test
      port: 2525
      user: relay-user
      tls:
        mode: starttls
    from:
      name: ZIPCODES
      address: mail@example.test
    reply_to: reply@example.test
    events: [security_alert, backup_failed]
  database_error:
    enabled: false
    failures: 5
    repeat: 2h
  disk_low:
    enabled: false
    threshold_percent: 90
    repeat: 3h
`), cfg); err != nil {
		t.Fatal(err)
	}
	notifications := cfg.Server.Notifications
	if notifications.WebUI.Position != "bottom-left" || notifications.Email.SMTP.Host != "mail.example.test" || notifications.Email.SMTP.Port != 2525 || notifications.Email.SMTP.Username != "relay-user" || notifications.Email.SMTP.TLS != "starttls" || notifications.Email.From.Name != "ZIPCODES" || notifications.Email.From.Email != "mail@example.test" || notifications.Email.ReplyTo != "reply@example.test" {
		t.Fatalf("canonical notify settings were not bridged to runtime: %#v", notifications)
	}
	if !reflect.DeepEqual(notifications.Email.Events, []string{"security_alert", "backup_failed"}) || notifications.DatabaseError.Enabled || notifications.DiskLow.ThresholdPercent != 90 {
		t.Fatalf("canonical notify switches were not bridged to runtime: %#v", notifications)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(encoded, &root); err != nil {
		t.Fatal(err)
	}
	server, _ := root["server"].(map[string]any)
	if _, exists := server["notifications"]; exists {
		t.Fatal("server.notifications was serialized beside canonical notify")
	}
	notify, _ := root["notify"].(map[string]any)
	email, _ := notify["email"].(map[string]any)
	smtp, _ := email["smtp"].(map[string]any)
	from, _ := email["from"].(map[string]any)
	events, _ := email["events"].([]any)
	tls, _ := smtp["tls"].(map[string]any)
	if smtp["host"] != "mail.example.test" || smtp["port"] != 2525 || smtp["user"] != "relay-user" || tls["mode"] != "starttls" || from["address"] != "mail@example.test" || !reflect.DeepEqual(events, []any{"security_alert", "backup_failed"}) {
		t.Fatalf("nested notify keys were not serialized: %#v", email)
	}
	for _, flattened := range []string{"smtp_host", "smtp_port", "username", "email", "events_security_alert"} {
		if _, exists := email[flattened]; exists {
			t.Fatalf("flattened notify key %q was serialized", flattened)
		}
	}
}

func TestSMTPSecretUsesCanonicalNotifyPath(t *testing.T) {
	secrets := SecretsConfig{
		Notify: SecretNotifyConfig{Email: SecretNotifyEmailConfig{SMTPPassword: "smtp-secret"}},
		Server: SecretServerConfig{Notifications: SecretNotificationsConfig{Email: SecretEmailConfig{SMTP: SecretSMTPConfig{Password: "smtp-secret"}}}},
	}
	encoded, err := yaml.Marshal(secrets)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(encoded, &root); err != nil {
		t.Fatal(err)
	}
	server, _ := root["server"].(map[string]any)
	if _, exists := server["notifications"]; exists {
		t.Fatal("legacy server.notifications was serialized in secrets.yml")
	}
	notify, _ := root["notify"].(map[string]any)
	email, _ := notify["email"].(map[string]any)
	smtp, _ := email["smtp"].(map[string]any)
	if smtp["password"] != "smtp-secret" {
		t.Fatalf("canonical SMTP secret = %#v", smtp["password"])
	}
	var decoded SecretsConfig
	if err := yaml.Unmarshal([]byte("notify:\n  email:\n    smtp:\n      password: canonical-secret\n"), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Notify.Email.SMTPPassword != "canonical-secret" || decoded.Server.Notifications.Email.SMTP.Password != "canonical-secret" {
		t.Fatalf("canonical SMTP secret was not loaded: %#v", decoded)
	}
}

func TestCanonicalMetricsLokiConfigurationUsesRootMetricsSection(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`metric:
  loki:
    enabled: true
    url: https://logs.example.test/loki/api/v1/push
    debug: true
    tenant: example
    environment: production
  allow_unauthenticated: true
`), cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.Logs.Remote.Loki.Enabled || cfg.Server.Logs.Remote.Loki.PushURL != "https://logs.example.test/loki/api/v1/push" || !cfg.Server.Logs.Remote.Loki.Debug || cfg.Server.Logs.Remote.Loki.TenantID != "example" || cfg.Server.Logs.Remote.Loki.Environment != "production" {
		t.Fatalf("canonical Loki config was not bridged to runtime: %#v", cfg.Server.Logs.Remote.Loki)
	}
	if !cfg.Server.Metrics.Auth.AllowUnauthenticated {
		t.Fatal("canonical metrics.allow_unauthenticated was not bridged to runtime")
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(encoded, &values); err != nil {
		t.Fatal(err)
	}
	metrics, _ := values["metric"].(map[string]any)
	loki, _ := metrics["loki"].(map[string]any)
	if loki["url"] != "https://logs.example.test/loki/api/v1/push" || loki["debug"] != true {
		t.Fatalf("canonical Loki config was not serialized: %#v", loki)
	}
	server, _ := values["server"].(map[string]any)
	if _, exists := server["metrics"]; exists {
		t.Fatal("server.metrics was serialized beside canonical metrics")
	}
}

func TestCanonicalSyslogTLSConfigurationUsesFlatKeys(t *testing.T) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(`logging:
  syslog:
    enabled: true
    transport: tls
    tls:
      verify: false
      ca: ssl/collector-ca.pem
      cert: ssl/collector-client.pem
      key: ssl/collector-key.pem
`), cfg); err != nil {
		t.Fatal(err)
	}
	syslog := cfg.Log.Syslog
	if !syslog.Enabled || syslog.TLSVerifyPeer || syslog.TLSCAFile != "ssl/collector-ca.pem" || syslog.TLSClientCert != "ssl/collector-client.pem" || syslog.TLSClientKey != "ssl/collector-key.pem" {
		t.Fatalf("flat syslog TLS keys were not loaded: %#v", syslog)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(encoded, &values); err != nil {
		t.Fatal(err)
	}
	logConfig, _ := values["logging"].(map[string]any)
	syslogConfig, _ := logConfig["syslog"].(map[string]any)
	tls, _ := syslogConfig["tls"].(map[string]any)
	if tls["verify"] != false || tls["ca"] != "ssl/collector-ca.pem" || tls["cert"] != "ssl/collector-client.pem" || tls["key"] != "ssl/collector-key.pem" {
		t.Fatalf("nested syslog TLS keys were not serialized: %#v", syslogConfig)
	}
}

func TestLoggingConfigValidationFallsBackToDefaults(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Level = "verbose"
	cfg.Server.Logs.Access.Format = "unknown"
	cfg.Server.Logs.Defaults.Rotate = "weekly,invalid"
	cfg.Server.Logs.Defaults.Keep = "-2"
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if cfg.Server.Logs.Level != "" || cfg.Server.Logs.Access.Format != "apache" || cfg.Server.Logs.Defaults.Rotate != "weekly,50MB" || cfg.Server.Logs.Defaults.Keep != "none" {
		t.Fatalf("invalid logging settings were not reset: %+v", cfg.Server.Logs)
	}
}

func TestLoggingConfigValidationAcceptsApacheCommon(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Access.Format = "apache_common"
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if cfg.Server.Logs.Access.Format != "apache_common" {
		t.Fatalf("apache_common access format = %q", cfg.Server.Logs.Access.Format)
	}
}

func TestProtocolLoggingValidationKeepsKnownStreamsAndRejectsUnsafeSettings(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Protocol["tor"]["daemon"] = LogFileConfig{Filename: "tor-current.log", Format: "json"}
	cfg.Server.Logs.Protocol["tor"]["access"] = LogFileConfig{Filename: "i2pd.log", Format: "text"}
	cfg.Server.Logs.Protocol["i2p"]["daemon"] = LogFileConfig{Filename: `..\outside.log`, Format: "text"}
	cfg.Server.Logs.Protocol["tor"]["unknown"] = LogFileConfig{Filename: "unknown.log", Format: "text"}
	cfg.Server.Logs.Protocol["smtp"] = map[string]LogFileConfig{"delivery": {Filename: "mail.log", Format: "text"}}
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	tor := cfg.Server.Logs.Protocol["tor"]["daemon"]
	if tor.Filename != "tor-current.log" || tor.Format != "text" {
		t.Fatalf("Tor protocol log config = %#v", tor)
	}
	if got := cfg.Server.Logs.Protocol["tor"]["access"].Filename; got != "tor-access.log" {
		t.Fatalf("duplicate protocol filename = %q, want tor-access.log", got)
	}
	i2p := cfg.Server.Logs.Protocol["i2p"]["daemon"]
	if i2p.Filename != "i2pd.log" || i2p.Format != "text" {
		t.Fatalf("I2P protocol log config = %#v", i2p)
	}
	if _, exists := cfg.Server.Logs.Protocol["smtp"]; exists {
		t.Fatal("unknown protocol service configuration was retained")
	}
	if _, exists := cfg.Server.Logs.Protocol["tor"]["unknown"]; exists {
		t.Fatal("unknown protocol stream configuration was retained")
	}
}

func TestProtocolLoggingValidationUsesEffectiveFilenamesForCollisions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Protocol["email"]["delivery"] = LogFileConfig{Filename: "email-custom.log", Format: "text"}
	cfg.Server.Logs.Protocol["tor"]["daemon"] = LogFileConfig{Filename: "mail.log", Format: "text"}
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if got := cfg.Server.Logs.Protocol["email"]["delivery"].Filename; got != "email-custom.log" {
		t.Fatalf("renamed email stream = %q", got)
	}
	if got := cfg.Server.Logs.Protocol["tor"]["daemon"].Filename; got != "mail.log" {
		t.Fatalf("Tor stream was compared against an obsolete default filename: %q", got)
	}
}

func TestRemoteLoggingDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig().Server.Logs
	if defaults.Remote.Loki.Enabled || defaults.Remote.Syslog.Enabled || defaults.Remote.Loki.QueueCapacity != 10000 || defaults.Remote.Syslog.QueueCapacity != 10000 || defaults.Remote.Syslog.TLSVerifyPeer != true {
		t.Fatalf("remote logging defaults = %#v", defaults.Remote)
	}

	cfg := DefaultConfig()
	remote := &cfg.Server.Logs.Remote
	remote.Loki.Enabled = true
	remote.Loki.PushURL = (&url.URL{
		Scheme: "http",
		User:   url.UserPassword("user", "password"),
		Host:   "example.test",
		Path:   "/loki/api/v1/push",
	}).String()
	remote.Loki.Auth.Type = "unsupported"
	remote.Loki.BatchSize = 0
	remote.Loki.QueueCapacity = 0
	remote.Loki.FlushInterval = "invalid"
	remote.Syslog.Enabled = true
	remote.Syslog.Address = "collector.example.test/path"
	remote.Syslog.Transport = "stream"
	remote.Syslog.Facility = "invalid"
	remote.Syslog.QueueCapacity = 0
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if remote.Loki.Enabled || remote.Loki.PushURL != "" || remote.Loki.Auth.Type != "none" || remote.Loki.BatchSize != 1000 || remote.Loki.QueueCapacity != 10000 || remote.Loki.FlushInterval != "1s" {
		t.Fatalf("invalid Loki config was not safely normalized: %#v", remote.Loki)
	}
	if remote.Syslog.Enabled || remote.Syslog.Address != "" || remote.Syslog.Transport != "udp" || remote.Syslog.Facility != "user" || remote.Syslog.QueueCapacity != 10000 {
		t.Fatalf("invalid syslog config was not safely normalized: %#v", remote.Syslog)
	}
}

func TestRemoteLoggingAuthenticationCanBeStoredOnlyInSecrets(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Remote.Loki.Enabled = true
	cfg.Server.Logs.Remote.Loki.PushURL = "https://logs.example.test/loki/api/v1/push"
	cfg.Server.Logs.Remote.Loki.Auth.Type = "bearer"
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if !cfg.Server.Logs.Remote.Loki.Enabled {
		t.Fatal("valid bearer sink was disabled because its token is stored separately in secrets.yml")
	}
}

func TestRemoteLoggingRequiresExactLokiPushPath(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Logs.Remote.Loki.Enabled = true
	cfg.Server.Logs.Remote.Loki.PushURL = "https://logs.example.test/loki/api/v1/push/"
	defaults := DefaultConfig().Server.Logs
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if cfg.Server.Logs.Remote.Loki.Enabled {
		t.Fatal("Loki sink accepted a URL that does not end at the exact push endpoint")
	}
}

func TestRemoteLoggingDisablesPublicHTTPButAllowsPrivateHTTP(t *testing.T) {
	for _, test := range []struct {
		name    string
		url     string
		enabled bool
	}{
		{name: "public", url: "http://203.0.113.20/loki/api/v1/push"},
		{name: "private", url: "http://192.168.1.20/loki/api/v1/push", enabled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Server.Logs.Remote.Loki.Enabled = true
			cfg.Server.Logs.Remote.Loki.PushURL = test.url
			defaults := DefaultConfig().Server.Logs
			validateLoggingConfig(&cfg.Server.Logs, &defaults)
			if cfg.Server.Logs.Remote.Loki.Enabled != test.enabled {
				t.Fatalf("Loki enabled = %t, want %t", cfg.Server.Logs.Remote.Loki.Enabled, test.enabled)
			}
		})
	}
}

func TestRemoteLoggingBoundsBatchAndQueueSettings(t *testing.T) {
	cfg := DefaultConfig()
	defaults := DefaultConfig().Server.Logs
	cfg.Server.Logs.Remote.Loki.BatchSize = 10001
	cfg.Server.Logs.Remote.Loki.QueueCapacity = 100001
	validateLoggingConfig(&cfg.Server.Logs, &defaults)
	if cfg.Server.Logs.Remote.Loki.BatchSize != defaults.Remote.Loki.BatchSize || cfg.Server.Logs.Remote.Loki.QueueCapacity != defaults.Remote.Loki.QueueCapacity {
		t.Fatalf("oversized remote logging bounds were not reset: %#v", cfg.Server.Logs.Remote.Loki)
	}
}

func TestRemoteSyslogAddressValidation(t *testing.T) {
	for _, address := range []string{"collector.example.test", "collector.example.test:1514", "192.0.2.8", "2001:db8::1", "[2001:db8::1]:1514"} {
		if !validRemoteSyslogAddress(address) {
			t.Errorf("valid syslog address rejected: %q", address)
		}
	}
	for _, address := range []string{"", "collector.example.test/path", "collector.example.test:0", "collector.example.test:70000", "[2001:db8::1", "::ffff:192.0.2.1%zone"} {
		if validRemoteSyslogAddress(address) {
			t.Errorf("invalid syslog address accepted: %q", address)
		}
	}
	for _, address := range []string{"/run/zipcodes/syslog.sock", "/tmp/syslog collector.sock"} {
		if !validRemoteSyslogAddressForTransport(address, "udp") || !validRemoteSyslogAddressForTransport(address, "tcp") {
			t.Errorf("valid Unix syslog socket rejected: %q", address)
		}
		if validRemoteSyslogAddressForTransport(address, "tls") {
			t.Errorf("TLS accepted Unix syslog socket: %q", address)
		}
	}
	for _, address := range []string{"relative.sock", "/run/syslog\x00.sock"} {
		if validRemoteSyslogAddressForTransport(address, "udp") {
			t.Errorf("invalid Unix syslog socket accepted: %q", address)
		}
	}
}

func TestIPBlockAndAllowlistValidation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Security.Allowlist = []AllowlistEntry{
		{CIDR: "10.1.2.3"},
		{CIDR: "10.0.0.0/7", Description: "too broad"},
		{CIDR: "not-an-ip", Description: "invalid"},
	}
	cfg.Server.Security.IPBlock.Addresses = []AllowlistEntry{{CIDR: "203.0.113.9"}, {CIDR: "0.0.0.0/0", Description: "maintenance"}}
	validateConfig(cfg)
	if len(cfg.Server.Security.Allowlist) != 1 || cfg.Server.Security.Allowlist[0].CIDR != "10.1.2.3/32" || cfg.Server.Security.Allowlist[0].Description != "(no description)" {
		t.Fatalf("validated allowlist = %#v", cfg.Server.Security.Allowlist)
	}
	if len(cfg.Server.Security.IPBlock.Addresses) != 2 || cfg.Server.Security.IPBlock.Addresses[0].CIDR != "203.0.113.9/32" || cfg.Server.Security.IPBlock.Addresses[0].Description != "(no description)" || cfg.Server.Security.IPBlock.Addresses[1].CIDR != "0.0.0.0/0" {
		t.Fatalf("validated permanent blocks = %#v", cfg.Server.Security.IPBlock.Addresses)
	}
}

func TestWebSecurityHeaderDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig()
	if !defaults.Web.HSTS.Enabled || defaults.Web.HSTS.MaxAgeSeconds != 63072000 || !defaults.Web.HSTS.IncludeSubdomains || !defaults.Web.HSTS.Preload {
		t.Fatalf("HSTS defaults = %#v", defaults.Web.HSTS)
	}
	if defaults.Web.Reports.RateLimitPerMinute != 60 || defaults.Web.Reports.RateLimitPerIPBurst != 10 {
		t.Fatalf("report defaults = %#v", defaults.Web.Reports)
	}
	if !defaults.Web.CSP.Enabled || defaults.Web.CSP.Mode != "" || !defaults.Web.CSP.ReportsEnabled || defaults.Web.CSP.ReportsSampleRate != 1 {
		t.Fatalf("CSP defaults = %#v", defaults.Web.CSP)
	}
	if defaults.Web.Headers.COOP != "unsafe-none" || defaults.Web.Headers.COEP != "unsafe-none" || defaults.Web.Headers.CORP != "cross-origin" || !defaults.Web.Headers.HonorSecGPC || defaults.Web.Headers.HonorDNT {
		t.Fatalf("security header defaults = %#v", defaults.Web.Headers)
	}
	if !defaults.Web.Headers.NEL.Enabled || defaults.Web.Headers.NEL.MaxAgeSeconds != 2592000 || defaults.Web.Headers.NEL.SampleRate != 1 {
		t.Fatalf("NEL defaults = %#v", defaults.Web.Headers.NEL)
	}

	defaults.Web.Headers.COOP = "invalid"
	defaults.Web.Headers.NEL.MaxAgeSeconds = -1
	defaults.Web.Headers.NEL.SampleRate = 0.5
	defaults.Web.CSP.Mode = "invalid"
	defaults.Web.CSP.ScriptSrcExtra = "https://valid.example; frame-ancestors *"
	defaults.Web.Reports.RateLimitPerIPBurst = 999
	validateConfig(defaults)
	if defaults.Web.Headers.COOP != "unsafe-none" || defaults.Web.Headers.NEL.MaxAgeSeconds != 2592000 || defaults.Web.Headers.NEL.SampleRate != 0.5 || defaults.Web.CSP.Mode != "" || defaults.Web.CSP.ScriptSrcExtra != "" || defaults.Web.Reports.RateLimitPerIPBurst != 10 {
		t.Fatalf("invalid security header settings were not normalized: headers=%#v csp=%#v reports=%#v", defaults.Web.Headers, defaults.Web.CSP, defaults.Web.Reports)
	}
}

func TestIPBlockCleanupTaskCannotBeDisabled(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Scheduler.Tasks["ip_block_cleanup"] = ScheduledTaskConfig{Enabled: false}
	validateConfig(cfg)
	if task := cfg.Server.Scheduler.Tasks["ip_block_cleanup"]; !task.Enabled || task.Schedule != "@every 1m" {
		t.Fatalf("IP block cleanup task = %#v", task)
	}
}

func TestCookieKeyRotationDefaultScheduleIsMandatory(t *testing.T) {
	cfg := DefaultConfig()
	task := cfg.Server.Scheduler.Tasks["cookie_key_rotation"]
	if !task.Enabled || task.Schedule != "20 3 * * *" {
		t.Fatalf("cookie key rotation default = %#v", task)
	}
}

func TestNonSkippableSchedulerTasksCannotBeDisabled(t *testing.T) {
	cfg := DefaultConfig()
	for _, name := range []string{"cookie_key_rotation", "health_probe", "healthcheck_self", "i2p_health", "keyserver_retry", "log_rotation", "security_cleanup", "ssl_renewal", "token_cleanup", "tor_health"} {
		cfg.Server.Scheduler.Tasks[name] = ScheduledTaskConfig{Enabled: false, Schedule: "@every 2h"}
	}
	validateConfig(cfg)
	for _, name := range []string{"cookie_key_rotation", "health_probe", "healthcheck_self", "i2p_health", "keyserver_retry", "log_rotation", "security_cleanup", "ssl_renewal", "token_cleanup", "tor_health"} {
		if task := cfg.Server.Scheduler.Tasks[name]; !task.Enabled || task.Schedule != "@every 2h" {
			t.Errorf("non-skippable task %s = %#v; want enabled with configured schedule preserved", name, task)
		}
	}
	if task := cfg.Server.Scheduler.Tasks["backup_daily"]; !task.Enabled {
		t.Fatalf("optional backup_daily task unexpectedly disabled: %#v", task)
	}
	cfg.Server.Scheduler.Tasks["backup_daily"] = ScheduledTaskConfig{Enabled: false, Schedule: "@every 6h"}
	validateConfig(cfg)
	if task := cfg.Server.Scheduler.Tasks["backup_daily"]; task.Enabled || task.Schedule != "@every 6h" {
		t.Fatalf("optional backup_daily task = %#v; want disabled with configured schedule", task)
	}
}

func TestPublicIPRefreshTaskDefaultCanBeDisabled(t *testing.T) {
	cfg := DefaultConfig()
	task, ok := cfg.Server.Scheduler.Tasks["public_ip_refresh"]
	if !ok || !task.Enabled || task.Schedule != "@every 12h" {
		t.Fatalf("public IP refresh default = %#v, present=%t", task, ok)
	}
	cfg.Server.Scheduler.Tasks["public_ip_refresh"] = ScheduledTaskConfig{Enabled: false, Schedule: "@every 6h"}
	validateConfig(cfg)
	if task := cfg.Server.Scheduler.Tasks["public_ip_refresh"]; task.Enabled || task.Schedule != "@every 6h" {
		t.Fatalf("disabled public IP refresh task = %#v", task)
	}
}

func TestWriteUpdateBranchDropIn(t *testing.T) {
	base := filepath.Join(os.TempDir(), OrgName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "zipcodes-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.MkdirAll(filepath.Join(dir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "server.d", "maintenance.yml")
	if err := os.WriteFile(path, []byte("server:\n  update:\n    branch: stable\n  maintenance:\n    cleanup:\n      disk_threshold: 80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteUpdateBranch(dir, "daily"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	server := got["server"].(map[string]any)
	if server["update"].(map[string]any)["branch"] != "devel" {
		t.Fatalf("branch not normalized: %s", data)
	}
	if server["maintenance"].(map[string]any)["cleanup"].(map[string]any)["disk_threshold"] != 80 {
		t.Fatalf("unrelated drop-in setting lost: %s", data)
	}
}

func TestLoadCLIDistributionSettingsFromMaintenanceDropIn(t *testing.T) {
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "server.d", "maintenance.yml"), []byte("cli:\n  binary_download:\n    dir: /srv/zipcodes-cli\n    require_auth: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CLI.BinaryDownload.Dir != "/srv/zipcodes-cli" || !cfg.CLI.BinaryDownload.RequireAuth {
		t.Fatalf("CLI binary distribution config = %#v", cfg.CLI.BinaryDownload)
	}
}

func TestConfigurationLoadSaveUsesCanonicalDefaults(t *testing.T) {
	dir := t.TempDir()
	currentPath := filepath.Join(dir, "server.yml")
	cfg, err := LoadFile(currentPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebUI.Theme != "dark" || cfg.Server.Branding.Title != "Zipcodes API" {
		t.Fatalf("canonical defaults = %#v", cfg)
	}
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	if got := Get(); got.Server.Address != "[::]" {
		t.Fatalf("defaults not retained: %#v", got.Server)
	}
	if got := GetCORS(); got != "*" {
		t.Fatalf("CORS = %q", got)
	}
	if got := GetTheme(); got != "dark" {
		t.Fatalf("theme = %q", got)
	}
	if err := PersistPGPPublication(false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(currentPath)
	if err != nil || !strings.Contains(string(data), "publish_pgp_key: false") {
		t.Fatalf("PGP publication setting not persisted: %q error=%v", data, err)
	}
}

func TestConfigurationDefaultsAndErrors(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Lang != "" {
		t.Fatalf("language default = %q, want unset for system resolution", cfg.Lang)
	}
	webUI := cfg.Server.Notifications.WebUI
	if webUI.Position != "top-right" || webUI.Duration != 3 || webUI.WarningDuration != 5 {
		t.Fatalf("WebUI notification defaults = %+v", webUI)
	}
	if cfg.Server.Address != "[::]" || cfg.WebUI.Theme != "dark" || cfg.WebSecurity.CORS != "*" || !cfg.Web.Security.PublishPGPKey {
		t.Fatalf("defaults = %#v", cfg)
	}
	if cfg.Server.TrustedProxies.ClientIPHeader != "auto" {
		t.Fatalf("trusted proxy client IP header default = %q, want auto", cfg.Server.TrustedProxies.ClientIPHeader)
	}
	if cfg.Server.Security.Reports.RetentionDays != 365 {
		t.Fatalf("security report retention default = %d, want 365", cfg.Server.Security.Reports.RetentionDays)
	}
	if cfg.Server.Maintenance.SelfHealing.RetryInterval != "30s" || cfg.Server.Maintenance.SelfHealing.MaxAttempts != 0 || cfg.Server.Maintenance.Cleanup.LogRetentionDays != 7 || !cfg.Server.Maintenance.Notify.OnEnter || !cfg.Server.Maintenance.Notify.OnExit {
		t.Fatalf("maintenance defaults = %+v", cfg.Server.Maintenance)
	}
	if cfg.Server.RateLimit.Strict != (RateLimitRule{Requests: 10, Window: 900}) || cfg.Server.RateLimit.AuthFailures != (AuthFailureRateLimitRule{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1000}) {
		t.Fatalf("strict/auth failure rate-limit defaults = %#v / %#v", cfg.Server.RateLimit.Strict, cfg.Server.RateLimit.AuthFailures)
	}
	cfg.Server.RateLimit.AuthFailures.PrefixRequests = 0
	cfg.Server.RateLimit.AuthFailures.GlobalRequests = 1_000_001
	cfg.Server.Security.Reports.RetentionDays = 0
	cfg.Server.Maintenance.SelfHealing.RetryInterval = "0s"
	cfg.Server.Maintenance.SelfHealing.MaxAttempts = -1
	cfg.Server.Maintenance.Cleanup.LogRetentionDays = 0
	cfg.Server.Notifications.WebUI = WebUINotificationConfig{Position: "middle", Duration: -1, WarningDuration: 301}
	taskConfig := cfg.Server.Scheduler.Tasks["backup_daily"]
	taskConfig.Timeout = "not-a-duration"
	cfg.Server.Scheduler.Tasks["backup_daily"] = taskConfig
	validateConfig(cfg)
	if cfg.Server.RateLimit.AuthFailures.PrefixRequests != 20 || cfg.Server.RateLimit.AuthFailures.GlobalRequests != 1000 {
		t.Fatalf("invalid failed-auth budgets were not defaulted: %+v", cfg.Server.RateLimit.AuthFailures)
	}
	if cfg.Server.Notifications.WebUI != (WebUINotificationConfig{Position: "top-right", Duration: 3, WarningDuration: 5}) {
		t.Fatalf("invalid WebUI notification settings were not defaulted: %+v", cfg.Server.Notifications.WebUI)
	}
	if cfg.Server.Security.Reports.RetentionDays != 365 {
		t.Fatalf("invalid security report retention was not defaulted: %d", cfg.Server.Security.Reports.RetentionDays)
	}
	if cfg.Server.Maintenance.SelfHealing.RetryInterval != "30s" || cfg.Server.Maintenance.SelfHealing.MaxAttempts != 0 || cfg.Server.Maintenance.Cleanup.LogRetentionDays != 7 {
		t.Fatalf("invalid maintenance settings were not defaulted: %+v", cfg.Server.Maintenance)
	}
	if cfg.Server.Scheduler.Tasks["backup_daily"].Timeout != "" {
		t.Fatalf("invalid scheduler timeout was not reset to the 1h default: %q", cfg.Server.Scheduler.Tasks["backup_daily"].Timeout)
	}
	if got := formatStringSlice(nil); got != "[]" {
		t.Fatalf("empty slice = %q", got)
	}
	if got := formatStringSlice([]string{"/", "/api"}); got != `["/", "/api"]` {
		t.Fatalf("slice = %q", got)
	}
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(filepath.Join(file, "server.yml")); err == nil {
		t.Fatal("Load succeeded below a file")
	}
	bad := filepath.Join(t.TempDir(), "bad.yml")
	if err := os.WriteFile(bad, []byte("web-ui: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFile(bad)
	if err != nil || loaded.WebUI.Theme != "dark" {
		t.Fatalf("invalid YAML should fall back to defaults: cfg=%#v err=%v", loaded, err)
	}
	if GetCORS() == "" {
		t.Fatal("CORS default was empty")
	}
}

func TestValidClientIPHeader(t *testing.T) {
	for _, header := range []string{"auto", " Auto ", "X-Forwarded-For", "forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"} {
		if !validClientIPHeader(header) {
			t.Errorf("validClientIPHeader(%q) = false", header)
		}
	}
	for _, header := range []string{"", "X-Forwarded-Host", "Authorization", "Bad Header"} {
		if validClientIPHeader(header) {
			t.Errorf("validClientIPHeader(%q) = true", header)
		}
	}
}

func TestLoadLanguageSettingAndFirstRunState(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.FirstRun {
		t.Fatal("new configuration did not set runtime first-run state")
	}
	cfg.Server.Address = "::1"
	if err := saveConfig(cfg, path); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Address != "::1" {
		t.Fatalf("reloaded address = %q, want ::1", cfg.Server.Address)
	}
	if cfg.Runtime.FirstRun {
		t.Fatal("existing configuration incorrectly set runtime first-run state")
	}
}

func TestLoadWebUINotificationSettingsFromYAML(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	data := []byte("notify:\n  webui:\n    position: bottom-left\n    duration: 0\n    warning_duration: 15\n")
	writeConfigTestFile(t, path, string(data))
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := WebUINotificationConfig{Position: "bottom-left", Duration: 0, WarningDuration: 15}
	if cfg.Server.Notifications.WebUI != want {
		t.Fatalf("loaded WebUI notification settings = %+v, want %+v", cfg.Server.Notifications.WebUI, want)
	}
}

func TestTorConfigurationDefaultsValidationAndDropIn(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Tor.Enabled || cfg.Tor.PublishAddress || cfg.Tor.ContactEmail != "" || cfg.Tor.Outbound || cfg.Tor.Binary != "" {
		t.Fatalf("Tor defaults = %#v", cfg.Tor)
	}
	if cfg.I2P.Enabled != isApplicationContainer() || cfg.I2P.PublishAddress || cfg.I2P.Binary != "" || cfg.I2P.SAMAddress != "" {
		t.Fatalf("I2P defaults = %#v", cfg.I2P)
	}

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigTestFile(t, filepath.Join(dir, "server.yml"), "server:\n  fqdn: tor.example.test\ntor:\n  enabled: false\n  binary: /usr/bin/tor\n  publish_address: false\n  contact_email: tor@example.test\n  outbound: true\n  max_circuits: 99\ni2p:\n  enabled: false\n  binary: /usr/bin/i2pd\n  sam_address: ''\n  publish_address: false\n  virtual_port: 9999\n")
	dropIn := "tor:\n  enabled: true\n  publish_address: true\ni2p:\n  enabled: true\n  publish_address: true\n"
	if err := os.WriteFile(filepath.Join(dir, "server.d", "tor.yml"), []byte(dropIn), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFile(filepath.Join(dir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Tor.Enabled || !loaded.Tor.PublishAddress || loaded.Tor.ContactEmail != "tor@example.test" || loaded.Tor.Binary != "/usr/bin/tor" || !loaded.Tor.Outbound {
		t.Fatalf("loaded Tor configuration = %#v", loaded.Tor)
	}
	if !loaded.I2P.Enabled || !loaded.I2P.PublishAddress || loaded.I2P.Binary != "/usr/bin/i2pd" || loaded.I2P.SAMAddress != "" {
		t.Fatalf("loaded I2P configuration = %#v", loaded.I2P)
	}
	encoded, err := yaml.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	var encodedValues map[string]any
	if err := yaml.Unmarshal(encoded, &encodedValues); err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(encodedValues, []string{"tor", "enabled"}); !exists {
		t.Fatal("serialized config omitted canonical top-level tor settings")
	}
	if _, exists := getPath(encodedValues, []string{"i2p", "enabled"}); !exists {
		t.Fatal("serialized config omitted canonical top-level i2p settings")
	}
	if _, exists := getPath(encodedValues, []string{"server", "tor"}); exists {
		t.Fatal("serialized config emitted legacy server.tor")
	}
	if _, exists := getPath(encodedValues, []string{"server", "i2p"}); exists {
		t.Fatal("serialized config emitted legacy server.i2p")
	}
	if _, exists := getPath(encodedValues, []string{"tor", "max_circuits"}); exists {
		t.Fatal("serialized config emitted fixed Tor values as settings")
	}
	if _, exists := getPath(encodedValues, []string{"i2p", "virtual_port"}); exists {
		t.Fatal("serialized config emitted fixed I2P values as settings")
	}
}

func TestI2PEnabledEnvironmentSeedsFirstRunOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	t.Setenv("I2P_ENABLED", "true")
	first, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Runtime.FirstRun || !first.I2P.Enabled {
		t.Fatalf("first-run I2P config = firstRun:%t enabled:%t", first.Runtime.FirstRun, first.I2P.Enabled)
	}
	t.Setenv("I2P_ENABLED", "false")
	second, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if second.Runtime.FirstRun || !second.I2P.Enabled {
		t.Fatalf("subsequent I2P config = firstRun:%t enabled:%t; init-only environment changed persisted value", second.Runtime.FirstRun, second.I2P.Enabled)
	}
}

func TestCanonicalWebConfigurationAndSEOValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	writeConfigTestFile(t, path, "seo:\n  canonical: https://example.test\n  title_separator: ' -- '\n  meta_tags:\n    custom_tag: value\n    description: ignored\n    'bad name': ignored\n  sitemap:\n    max_urls: 50000\n  feed:\n    max_items: 200\nweb:\n  cors: 'https://app.example.test,https://admin.example.test'\n  ui:\n    theme: light\n    accent: '#112233'\n  robots:\n    allow: ['/']\n    deny: ['/private']\n")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Web.UI.Theme != "light" || cfg.WebUI.Theme != "light" || cfg.Web.UI.Accent != "#112233" {
		t.Fatalf("UI config did not load: %#v", cfg.Web)
	}
	if cfg.Web.Robots.Deny[0] != "/private" || cfg.WebRobots.Deny[0] != "/private" {
		t.Fatalf("robots config did not load: %#v", cfg.Web)
	}
	if cfg.Server.SEO.Canonical != "https://example.test" || cfg.Server.SEO.TitleSeparator != " -- " || len(cfg.Server.SEO.MetaTags) != 1 {
		t.Fatalf("SEO config did not load/validate: %#v", cfg.Server.SEO)
	}
	if len(cfg.Server.CORS.AllowedOrigins) != 2 || cfg.Server.CORS.AllowedOrigins[1] != "https://admin.example.test" {
		t.Fatalf("CORS origins = %#v", cfg.Server.CORS.AllowedOrigins)
	}

	cfg.Server.SEO.Canonical = "http://insecure.example.test"
	cfg.Server.SEO.TitleSeparator = "way too long"
	cfg.Server.SEO.Sitemap.MaxURLs = 50001
	cfg.Server.SEO.Feed.MaxItems = 201
	cfg.Web.UI.Accent = "red"
	cfg.Server.CORS.AllowedOrigins = []string{"*", "https://other.example.test"}
	validateConfig(cfg)
	defaults := DefaultConfig()
	if cfg.Server.SEO.Canonical != defaults.Server.SEO.Canonical || cfg.Server.SEO.TitleSeparator != defaults.Server.SEO.TitleSeparator || cfg.Server.SEO.Sitemap.MaxURLs != defaults.Server.SEO.Sitemap.MaxURLs || cfg.Server.SEO.Feed.MaxItems != defaults.Server.SEO.Feed.MaxItems || cfg.Web.UI.Accent != defaults.Web.UI.Accent || len(cfg.Server.CORS.AllowedOrigins) != 1 || cfg.Server.CORS.AllowedOrigins[0] != "*" {
		t.Fatalf("invalid web settings were not reset: seo=%#v ui=%#v cors=%#v", cfg.Server.SEO, cfg.Web.UI, cfg.Server.CORS)
	}
}

func TestWebCSRFConfigurationLoadsAndValidates(t *testing.T) {
	defaults := DefaultConfig().Web.CSRF
	if !defaults.Enabled || defaults.Secure != "auto" || len(defaults.ExemptPaths) != 0 {
		t.Fatalf("CSRF defaults = %#v", defaults)
	}
	path := filepath.Join(t.TempDir(), "server.yml")
	contents := "web:\n  csrf:\n    enabled: false\n    secure: 'true'\n    exempt_paths: [/external/*]\n"
	writeConfigTestFile(t, path, contents)
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Web.CSRF.Enabled || cfg.Web.CSRF.Secure != "true" || !reflect.DeepEqual(cfg.Web.CSRF.ExemptPaths, []string{"/external/*"}) {
		t.Fatalf("loaded CSRF config = %#v", cfg.Web.CSRF)
	}

	cfg.Web.CSRF.Secure = "sometimes"
	cfg.Web.CSRF.ExemptPaths = []string{"/api/**", "https://example.test/hook", "/malformed/[", "/external/*"}
	validateConfig(cfg)
	if cfg.Web.CSRF.Secure != defaults.Secure || !reflect.DeepEqual(cfg.Web.CSRF.ExemptPaths, []string{"/external/*"}) {
		t.Fatalf("invalid CSRF settings were not normalized: %#v", cfg.Web.CSRF)
	}
}

func TestWebLLMsConfigurationValidatesCustomSections(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Web.LLMs.IncludeEndpoints || cfg.Web.LLMs.IncludeSchemas || len(cfg.Web.LLMs.CustomSections) != 0 {
		t.Fatalf("llms defaults = %#v", cfg.Web.LLMs)
	}
	cfg.Web.LLMs.IncludeEndpoints = false
	cfg.Web.LLMs.IncludeSchemas = true
	cfg.Web.LLMs.CustomSections = []WebLLMsCustomSection{
		{Title: "  First  ", Content: "safe"},
		{Title: "", Content: "empty title"},
		{Title: strings.Repeat("x", 81), Content: "long title"},
		{Title: "Long content", Content: strings.Repeat("x", 4097)},
	}
	for index := 0; index < 11; index++ {
		cfg.Web.LLMs.CustomSections = append(cfg.Web.LLMs.CustomSections, WebLLMsCustomSection{Title: fmt.Sprintf("Section %d", index), Content: "valid"})
	}
	validateConfig(cfg)
	if cfg.Web.LLMs.IncludeEndpoints || !cfg.Web.LLMs.IncludeSchemas {
		t.Fatalf("llms flags were not preserved: %#v", cfg.Web.LLMs)
	}
	if len(cfg.Web.LLMs.CustomSections) != 10 {
		t.Fatalf("validated custom section count = %d, want 10", len(cfg.Web.LLMs.CustomSections))
	}
	if cfg.Web.LLMs.CustomSections[0].Title != "First" {
		t.Fatalf("custom section title was not trimmed: %q", cfg.Web.LLMs.CustomSections[0].Title)
	}
}

func TestLoadWebLLMsConfigurationFromYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	data := []byte("web:\n  llms:\n    include_endpoints: false\n    include_schemas: true\n    custom_sections:\n      - title: Operator notes\n        content: '[guide](https://docs.example.test)'\n")
	writeConfigTestFile(t, path, string(data))
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Web.LLMs.IncludeEndpoints || !cfg.Web.LLMs.IncludeSchemas {
		t.Fatalf("loaded llms flags = %#v", cfg.Web.LLMs)
	}
	if len(cfg.Web.LLMs.CustomSections) != 1 || cfg.Web.LLMs.CustomSections[0].Title != "Operator notes" || cfg.Web.LLMs.CustomSections[0].Content != "[guide](https://docs.example.test)" {
		t.Fatalf("loaded llms custom sections = %#v", cfg.Web.LLMs.CustomSections)
	}
}

func TestGeneratedServerConfigOmitsAreaSettings(t *testing.T) {
	data := generateConfigYAML(DefaultConfig())
	for _, forbidden := range []string{"branding:", "seo:", "web:", "web-ui:", "web-robots:", "web-security:", "cors:"} {
		if strings.Contains(data, forbidden) {
			t.Errorf("generated server.yml contains area setting %q", forbidden)
		}
	}
	if !strings.Contains(data, `spec_version: "`+SpecVersion+`"`) || strings.Contains(data, "pidfile:") {
		t.Fatal("generated server.yml did not record the canonical specification version")
	}
}

func TestMaintenanceConfigDefaultsSerialize(t *testing.T) {
	data, err := yaml.Marshal(DefaultConfig().Server.Maintenance)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"retry_interval: 30s", "max_attempts: 0", "log_retention_days: 7", "on_enter: true", "on_exit: true"} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("maintenance config omitted %q: %s", expected, data)
		}
	}
}

func TestPersistPGPPublicationUpdatesOwningDropIn(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropIn := filepath.Join(dropInDir, "security.yml")
	if err := os.WriteFile(dropIn, []byte("web:\n  security:\n    publish_pgp_key: true\n    policy: Keep this text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(filepath.Join(dir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	if err := PersistPGPPublication(false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "publish_pgp_key: false") || !strings.Contains(string(data), "policy: Keep this text") {
		t.Fatalf("drop-in setting was not updated without losing sibling values: %s", data)
	}
}

func TestContactConfigurationRolesAndFQDNDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := saveConfig(DefaultConfig(), path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("generated contact config is invalid YAML: %v", err)
	}
	server := document["server"].(map[string]any)
	for _, area := range []string{"branding", "seo", "contact", "security", "notifications", "pages"} {
		if _, exists := server[area]; exists {
			t.Errorf("generated server.yml contains area-owned server.%s", area)
		}
	}
	defaults := DefaultConfig()
	if defaults.Server.Security.Reports.RetentionDays != 365 || defaults.Server.Contact.Security.Webhooks == nil {
		t.Fatal("built-in contact/security defaults are incomplete")
	}

	configured := filepath.Join(t.TempDir(), "server.yml")
	t.Setenv("DOMAIN", "zip.example.test")
	writeConfigTestFile(t, configured, "contact:\n  abuse:\n    webhooks_generic: https://hooks.example.test/zipcodes\n")
	loaded, err := LoadFile(configured)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Server.Contact.Security.Email != "security@zip.example.test" {
		t.Fatalf("security contact default = %q", loaded.Server.Contact.Security.Email)
	}
	const webhookURL = "https://hooks.example.test/zipcodes"
	if got := loaded.Server.Contact.Abuse.Webhooks["generic"]; got != webhookURL {
		t.Fatalf("relocated webhook URL in runtime config = %q, want %q", got, webhookURL)
	}
	if got := loaded.Secrets.Server.Contact.Abuse.Webhooks["generic"]; got != webhookURL {
		t.Fatalf("relocated webhook URL in secrets = %q, want %q", got, webhookURL)
	}
	webhookSecret := loaded.Secrets.Server.Contact.Abuse.Webhooks["generic_secret"]
	if decoded, err := hex.DecodeString(webhookSecret); err != nil || len(decoded) != 32 {
		t.Fatalf("contact webhook secret was not generated and loaded: %q, err=%v", webhookSecret, err)
	}
	foundWebhookAuditKey := false
	for _, key := range loaded.Secrets.GeneratedKeys {
		if key == "contact.abuse.webhooks_generic" {
			foundWebhookAuditKey = true
		}
	}
	if !foundWebhookAuditKey {
		t.Fatalf("generated webhook secret audit key missing from configuration: %#v", loaded.Secrets.GeneratedKeys)
	}
}

func TestDropInConfigMergeOrderAndNullReset(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	dropInDirectory := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"10-branding.yml":  "branding:\n  title: First title\n  tagline: First tagline\nweb:\n  ui:\n    theme: light\n",
		"20-branding.yaml": "branding:\n  title: null\n  tagline: Final tagline\nannouncements:\n  enabled: true\n  messages:\n    - id: one\n      title: One\n      message: One\n    - id: two\n      title: Two\n      message: Two\n",
		"ignored.yml.bak":  "branding:\n  title: ignored\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dropInDirectory, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Branding.Title != DefaultConfig().Server.Branding.Title || cfg.Server.Branding.Tagline != "Final tagline" || cfg.WebUI.Theme != "light" || len(cfg.Web.Announcements.Messages) != 2 {
		t.Fatalf("merged config = branding %#v, theme %q, announcements %#v", cfg.Server.Branding, cfg.WebUI.Theme, cfg.Web.Announcements.Messages)
	}
}

func TestSMTPEnvironmentOverridesKeepPasswordInSecrets(t *testing.T) {
	for name, value := range map[string]string{
		"SMTP_HOST":       "mail.example.test",
		"SMTP_PORT":       "2525",
		"SMTP_USERNAME":   "relay-user",
		"SMTP_PASSWORD":   "mail-secret",
		"SMTP_TLS":        "starttls",
		"SMTP_FROM_NAME":  "Zipcodes",
		"SMTP_FROM_EMAIL": "no-reply@example.test",
	} {
		t.Setenv(name, value)
	}
	directory := t.TempDir()
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Notifications.Email.SMTP.Host != "mail.example.test" || cfg.Server.Notifications.Email.SMTP.Port != 2525 || cfg.Server.Notifications.Email.SMTP.Username != "relay-user" || cfg.Server.Notifications.Email.SMTP.TLS != "starttls" {
		t.Fatalf("SMTP settings did not honor environment overrides: %#v", cfg.Server.Notifications.Email.SMTP)
	}
	if cfg.Secrets.Server.Notifications.Email.SMTP.Password != "mail-secret" {
		t.Fatal("SMTP password environment override was not loaded into secrets")
	}
	serverFile, err := os.ReadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverFile), "mail-secret") {
		t.Fatal("SMTP password was written to server.yml")
	}
}

func TestCacheCredentialsMoveToSecretsAndInferBackend(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, configPath, "server:\n  operator_token: adm_test-only-00000000000000000000000000000000\ndb:\n  cache:\n    url: redis://:cache-url-secret@cache.example.test:6379/4\n    password: cache-field-secret\n")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "redis" || cfg.Server.Cache.Password != "cache-field-secret" || cfg.Server.Cache.URL != "redis://:cache-url-secret@cache.example.test:6379/4" {
		t.Fatalf("cache config after credential relocation = %+v", cfg.Server.Cache)
	}
	serverFile, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverFile), "cache-url-secret") || strings.Contains(string(serverFile), "cache-field-secret") {
		t.Fatal("cache credentials remain in server.yml")
	}
	secretFile, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretFile), "cache-url-secret") || !strings.Contains(string(secretFile), "cache-field-secret") {
		t.Fatal("cache credentials were not persisted in secrets.yml")
	}
}

func TestCacheURLEnvironmentIsFirstRunOnly(t *testing.T) {
	t.Setenv("CACHE_URL", "valkey://cache.example.test:6379/2")
	directory := t.TempDir()
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "valkey://cache.example.test:6379/2" {
		t.Fatalf("initial CACHE_URL config = %+v", cfg.Server.Cache)
	}
	t.Setenv("CACHE_URL", "redis://changed.example.test:6379/0")
	cfg, err = LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "valkey://cache.example.test:6379/2" {
		t.Fatalf("saved cache URL changed after first run: %+v", cfg.Server.Cache)
	}
}

func TestFirstRunCacheFieldsAreSeededAndPasswordIsSecret(t *testing.T) {
	t.Setenv("CACHE_URL", "")
	t.Setenv("CACHE_TYPE", "ReDiS")
	t.Setenv("CACHE_HOST", "cache.example.test")
	t.Setenv("CACHE_PORT", "6380")
	t.Setenv("CACHE_DB", "4")
	t.Setenv("CACHE_USER", "cache-user")
	t.Setenv("CACHE_PASSWORD", "cache-password-secret")

	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "redis" || cfg.Server.Cache.Host != "cache.example.test" || cfg.Server.Cache.Port != 6380 || cfg.Server.Cache.DB != 4 || cfg.Server.Cache.Username != "cache-user" || cfg.Server.Cache.Password != "cache-password-secret" {
		t.Fatalf("first-run cache fields = %#v", cfg.Server.Cache)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "cache-password-secret") || !strings.Contains(string(secretData), "password: cache-password-secret") {
		t.Fatalf("cache password persistence is unsafe: server=%s secrets=%s", serverData, secretData)
	}

	t.Setenv("CACHE_HOST", "changed.example.test")
	cfg, err = LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Host != "cache.example.test" || cfg.Server.Cache.Password != "cache-password-secret" {
		t.Fatalf("later environment values replaced saved cache settings: %#v", cfg.Server.Cache)
	}
}

func TestCacheURLTakesPrecedenceOverSeparateEnvironmentFields(t *testing.T) {
	t.Setenv("CACHE_URL", "valkey://cache.example.test:6379/2")
	t.Setenv("CACHE_TYPE", "redis")
	t.Setenv("CACHE_HOST", "ignored-cache.example.test")
	t.Setenv("CACHE_PASSWORD", "ignored-password-secret")
	logs := captureDatabaseConfigLogs(t)

	directory := t.TempDir()
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "valkey://cache.example.test:6379/2" || cfg.Server.Cache.Host == "ignored-cache.example.test" || cfg.Server.Cache.Password == "ignored-password-secret" {
		t.Fatalf("CACHE_URL did not take precedence: %#v", cfg.Server.Cache)
	}
	warning := logs.String()
	if strings.Count(warning, "Warning:") != 1 || !strings.Contains(warning, "CACHE_TYPE") || !strings.Contains(warning, "CACHE_HOST") || !strings.Contains(warning, "CACHE_PASSWORD") || strings.Contains(warning, "ignored-password-secret") || strings.Contains(warning, "ignored-cache.example.test") {
		t.Fatalf("CACHE_URL precedence warning is incomplete or exposes a value: %s", warning)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secretData), "ignored-password-secret") {
		t.Fatalf("ignored CACHE_PASSWORD was persisted: %s", secretData)
	}
}

func TestCacheHostUnixSocketUsesHostAndSeparateCredentials(t *testing.T) {
	t.Setenv("CACHE_URL", "")
	t.Setenv("CACHE_TYPE", "")
	t.Setenv("CACHE_HOST", "unix:///run/valkey/valkey.sock")
	t.Setenv("CACHE_PORT", "6385")
	t.Setenv("CACHE_DB", "3")
	t.Setenv("CACHE_USER", "cache-user")
	t.Setenv("CACHE_PASSWORD", "cache-password-secret")

	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "" || cfg.Server.Cache.Host != "unix:///run/valkey/valkey.sock" || cfg.Server.Cache.Port != 6379 || cfg.Server.Cache.DB != 3 || cfg.Server.Cache.Username != "cache-user" {
		t.Fatalf("Unix socket cache fields = %#v", cfg.Server.Cache)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serverData), "host: unix:///run/valkey/valkey.sock") || strings.Contains(string(serverData), "url: unix:///run/valkey/valkey.sock") || strings.Contains(string(serverData), "port: 6385") {
		t.Fatalf("Unix socket cache was not persisted as host with the socket port ignored: %s", serverData)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretData), "cache-password-secret") {
		t.Fatal("CACHE_PASSWORD was not persisted in secrets.yml")
	}
}

func TestCacheUnixSocketURLInfersValkey(t *testing.T) {
	t.Setenv("CACHE_URL", "unix:///run/valkey/valkey.sock?db=0")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "unix:///run/valkey/valkey.sock?db=0" {
		t.Fatalf("Unix socket cache config = %#v", cfg.Server.Cache)
	}
}

func TestCacheUnixSocketCredentialURLMovesToSecrets(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	urlValue := "unix://:cache-secret@/run/valkey/valkey.sock?db=2"
	writeConfigTestFile(t, configPath, "server:\n  operator_token: adm_test-only-00000000000000000000000000000000\ndb:\n  cache:\n    url: "+urlValue+"\n")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != urlValue {
		t.Fatalf("Unix socket cache config = %#v", cfg.Server.Cache)
	}
	serverFile, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverFile), "cache-secret") {
		t.Fatal("cache credential remains in server.yml")
	}
	secretFile, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretFile), "cache-secret") {
		t.Fatal("Unix socket cache credential was not persisted in secrets.yml")
	}
}

func TestPersistServerPortPreservesSettingsAndComments(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := "# operator comment\nserver:\n  # keep address note\n  address: 127.0.0.1\n  port: \"\"\n"
	writeConfigTestFile(t, path, original)
	if _, err := LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := PersistServerPort("64567"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "# operator comment\n") || !strings.Contains(string(data), "# keep address note") {
		t.Fatalf("operator comments were not retained: %s", data)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	server := values["server"].(map[string]any)
	if server["port"] != "64567" || server["address"] != "127.0.0.1" {
		t.Fatalf("persisted server settings = %#v", server)
	}
}

func TestPersistServerModePreservesSettingsAndRejectsUnsafeInputs(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  fqdn: api.example.test\n  mode: production\n  port: '8080'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PersistServerMode(path, "development"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	server := values["server"].(map[string]any)
	if server["mode"] != "development" || server["fqdn"] != "api.example.test" || server["port"] != "8080" {
		t.Fatalf("persisted server settings = %#v", server)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("server.yml mode = %v, error = %v; want 0600", info, err)
	}
	if err := PersistServerMode(path, "dev"); err == nil {
		t.Fatal("PersistServerMode accepted unsupported alias")
	}
	if err := PersistServerMode(filepath.Join(directory, "missing.yml"), "debug"); err == nil {
		t.Fatal("PersistServerMode accepted a missing config file")
	}
}

func TestPersistServerModeWritesTargetAndPreservesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	directory := t.TempDir()
	target := filepath.Join(directory, "outside.yml")
	if err := os.WriteFile(target, []byte("server:\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "server.yml")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := PersistServerMode(path, "debug"); err != nil {
		t.Fatalf("PersistServerMode() through symlink: %v", err)
	}
	linkInfo, err := os.Lstat(path)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("server.yml path info = %v, error = %v; want original symlink", linkInfo, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(data), "mode: debug") {
		t.Fatalf("resolved server.yml target = %q, error = %v; want updated mode", data, err)
	}
}

func TestSaveConfigCreatesDanglingSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	configDir := t.TempDir()
	targetDir := filepath.Join(t.TempDir(), "nested")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "server.yml")
	target := filepath.Join(targetDir, "server.yml")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := saveConfig(DefaultConfig(), path); err != nil {
		t.Fatalf("saveConfig() through dangling symlink: %v", err)
	}
	linkInfo, err := os.Lstat(path)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("server.yml path info = %v, error = %v; want original symlink", linkInfo, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("created target info = %v, error = %v; want mode 0600", info, err)
	}
}

func TestPersistSettingRefusesNestedSymlinkDropIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires elevated privileges on Windows")
	}
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "linked.yml")
	original := []byte("server:\n  port: 8123\n")
	if err := os.WriteFile(target, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dropInDir, "linked.yml")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := PersistSetting(configDir, []string{"server", "port"}, "8124"); err == nil {
		t.Fatal("PersistSetting wrote through a nested symlink drop-in")
	}
	data, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("symlink drop-in target = %q, error = %v; want unchanged source", data, err)
	}
}

func TestPersistServerModePreservesExistingOwner(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() != 0 {
		t.Skip("changing file ownership requires root on a Unix platform")
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const serviceUID = 65534
	const serviceGID = 65534
	if err := os.Chown(path, serviceUID, serviceGID); err != nil {
		t.Fatal(err)
	}
	if err := PersistServerMode(path, "debug"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	uid, gid, ok := fileOwner(info)
	if !ok || uid != serviceUID || gid != serviceGID {
		t.Fatalf("server.yml owner = %d:%d (available=%t), want %d:%d", uid, gid, ok, serviceUID, serviceGID)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("server.yml mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestRateLimitPositiveCountsHaveNoUndocumentedUpperCap(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.RateLimit.Read.Requests = 1000001
	cfg.Server.RateLimit.GlobalBurst = 1000001
	validateConfig(cfg)
	if cfg.Server.RateLimit.Read.Requests != 1000001 {
		t.Fatalf("read request limit = %d, want 1000001", cfg.Server.RateLimit.Read.Requests)
	}
	if cfg.Server.RateLimit.GlobalBurst != 1000001 {
		t.Fatalf("global burst = %d, want 1000001", cfg.Server.RateLimit.GlobalBurst)
	}
}
