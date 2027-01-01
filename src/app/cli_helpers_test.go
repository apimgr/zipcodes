package app

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/scheduler"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
	"github.com/apimgr/zipcodes/src/svcmgr"
)

func TestRunCommandShortCircuitsAndMaintenanceFlags(t *testing.T) {
	previousArgs, previousFlags := os.Args, flag.CommandLine
	t.Cleanup(func() {
		os.Args = previousArgs
		flag.CommandLine = previousFlags
	})
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "help", args: []string{"--help"}, want: "Usage: renamed-zipcodes [options]"},
		{name: "version", args: []string{"--version"}, want: "OS/Arch:"},
		{name: "update help", args: []string{"--update", "help"}, want: "branch <name>"},
		{name: "maintenance help", args: []string{"--maintenance=--help"}, want: "Maintenance:"},
		{name: "setup help", args: []string{"--maintenance", "setup", "help"}, want: "First-run setup creates server.yml"},
		{name: "maintenance on", args: []string{"--maintenance", "on"}, want: "Maintenance mode: ON"},
		{name: "maintenance off", args: []string{"--maintenance", "off"}, want: "Maintenance mode: OFF"},
	} {
		t.Run(test.name, func(t *testing.T) {
			flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
			flag.CommandLine.SetOutput(io.Discard)
			arguments := append([]string{"--config", t.TempDir()}, test.args...)
			configuration, err := config.Load(arguments)
			if err != nil {
				t.Fatal(err)
			}
			os.Args = append([]string{"renamed-zipcodes"}, arguments...)
			output := captureStdout(t, func() {
				if err := Run(context.Background(), configuration); err != nil {
					t.Fatalf("Run() = %v, want nil", err)
				}
			})
			if !strings.Contains(output, test.want) {
				t.Fatalf("runCommand output = %q, want %q", output, test.want)
			}
		})
	}
}

func TestServerHelpListsMaintenanceCommandFamiliesInEveryLocale(t *testing.T) {
	commands := []string{
		"--maintenance mode <production|development|debug>",
		"--maintenance setup",
		"--maintenance token",
		"--maintenance data",
		"--maintenance compliance report",
		"--maintenance email test",
		"--maintenance scheduler",
		"--maintenance config show",
	}
	for _, language := range []string{"en", "es", "fr", "de", "it", "ar"} {
		help := i18n.T(language, "cli.server_help", map[string]any{"command": "zipcodes", "version": "1.0.0", "docs": "https://example.test/docs"})
		for _, command := range commands {
			if !strings.Contains(help, command) {
				t.Errorf("%s server help omits %q", language, command)
			}
		}
	}
}

func TestRunCommandInvalidColorUsesUsageExitCodeAndHint(t *testing.T) {
	previousArgs, previousFlags, previousStderr := os.Args, flag.CommandLine, os.Stderr
	t.Cleanup(func() {
		os.Args, flag.CommandLine, os.Stderr = previousArgs, previousFlags, previousStderr
	})
	configuration, err := config.Load([]string{"--color=invalid", "--lang=es"})
	if err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	os.Args = []string{"zipcodes"}
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	if code := RunCommand(context.Background(), configuration); code != 2 {
		t.Fatalf("invalid color exit code = %d, want 2", code)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = previousStderr
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "Ejecute zipcodes --help") {
		t.Fatalf("usage error output = %q, want localized usage hint", output)
	}
}

func TestServiceHelpShowsLocalizedCurrentStatusRows(t *testing.T) {
	output := captureStdout(t, func() {
		if err := handleServiceCommandWithPaths("--help", svcmgr.UninstallPaths{}, "es"); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"Comandos de gestión del servicio:", "Servicio:", "Estado:", "Inicio auto:", "PID:"} {
		if !strings.Contains(output, want) {
			t.Errorf("service help output %q does not contain %q", output, want)
		}
	}
	if strings.Contains(output, "Service management commands:") {
		t.Fatalf("service help fell back to English: %q", output)
	}
}

func TestUpdateBranchCommandAndErrorPaths(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	if code := handleUpdateCommand("branch", nil, configDir, dataDir, false); code != 1 {
		t.Fatalf("branch without a value exit code = %d", code)
	}
	if code := handleUpdateCommand("branch invalid", nil, configDir, dataDir, false); code != 1 {
		t.Fatalf("invalid update branch exit code = %d", code)
	}
	if code := handleUpdateCommand("unknown", nil, configDir, dataDir, false); code != 1 {
		t.Fatalf("unknown update command exit code = %d", code)
	}
	if code := handleUpdateCommand("branch daily", nil, configDir, dataDir, false); code != 0 {
		t.Fatalf("valid update branch exit code = %d", code)
	}
	branchConfig, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil || !strings.Contains(string(branchConfig), "branch: devel") {
		t.Fatalf("normalized update branch config = %q, %v", branchConfig, err)
	}
}

func TestUpdateRollbackHelpAndUsage(t *testing.T) {
	configDir := t.TempDir()
	output := captureStdout(t, func() { printUpdateHelp("en", configDir) })
	if !strings.Contains(output, "rollback") {
		t.Fatalf("update help does not list rollback: %q", output)
	}
	if code := handleUpdateCommand("rollback extra", nil, configDir, t.TempDir(), false, "en"); code != 2 {
		t.Fatalf("rollback with extra arguments exit code = %d, want 2", code)
	}
}

func TestUpdateScheduleAndNoticeHelpers(t *testing.T) {
	zone := time.FixedZone("test", -5*60*60)
	after := time.Date(2026, time.January, 2, 6, 0, 0, 0, zone)
	if got := NextDailyRunAt(after, 6, 0); !got.Equal(after.AddDate(0, 0, 1)) {
		t.Fatalf("NextDailyRunAt() = %s", got)
	}
	if got := NextDailyRunAt(after, 7, 30); !got.Equal(time.Date(2026, time.January, 2, 7, 30, 0, 0, zone)) {
		t.Fatalf("nextDailyRunAt future time = %s", got)
	}
	if got := NextDailyRunIn(after, 6, 0, "invalid/zone"); !got.Equal(after.AddDate(0, 0, 1)) {
		t.Fatalf("nextDailyRunIn invalid zone = %s", got)
	}
	for value, want := range map[string]time.Duration{"5s": 5 * time.Second, "0s": 3 * time.Second, "bad": 3 * time.Second} {
		if got := ParseConfigDuration(value, 3*time.Second); got != want {
			t.Errorf("ParseConfigDuration(%q) = %s, want %s", value, got, want)
		}
	}
	dataDir := t.TempDir()
	if !FirstNotice(dataDir, "1.2.3") || FirstNotice(dataDir, "1.2.3") || !FirstNotice(dataDir, "1.2.4") {
		t.Fatal("firstNotice did not persist and compare the last notified version")
	}
}

func TestMainConfigurationHelpers(t *testing.T) {
	t.Run("notification secrets are redacted", func(t *testing.T) {
		if got := RedactNotificationError("smtp failed", nil); got != "smtp failed" {
			t.Fatalf("nil config redaction = %q", got)
		}
		cfg := config.DefaultConfig()
		cfg.Secrets.Server.Token = "owner-token"
		cfg.Secrets.Server.Security.EncryptionKey = "security-key"
		cfg.Secrets.Server.Notifications.Email.SMTP.Password = "smtp-password"
		cfg.Secrets.Backup.Encryption.Password = "backup-password"
		cfg.Secrets.Server.Database.Token = "database-token"
		got := RedactNotificationError("owner-token security-key smtp-password backup-password database-token", cfg)
		if strings.Contains(got, "token") || strings.Contains(got, "password") || strings.Contains(got, "security-key") || strings.Count(got, "[redacted]") != 5 {
			t.Fatalf("secret redaction = %q", got)
		}
	})
	t.Run("domain resolution trims and de-duplicates", func(t *testing.T) {
		t.Setenv("DOMAIN", " Example.test.,example.test, second.test ")
		got := ResolvedSSLDomains(nil)
		if strings.Join(got, ",") != "Example.test,second.test" {
			t.Fatalf("DOMAIN resolution = %#v", got)
		}
		t.Setenv("DOMAIN", "")
		if got := ResolvedSSLDomains([]string{"one.test", " one.test.", "two.test"}); strings.Join(got, ",") != "one.test,two.test" {
			t.Fatalf("configured domain resolution = %#v", got)
		}
	})
}

func TestStatusFormattingHelpers(t *testing.T) {
	for _, test := range []struct {
		state, status, provider, want string
	}{
		{"running", "healthy", "i2pd", "Running (i2pd)"},
		{"running", "healthy", "none", "Running"},
		{"no_provider", "unavailable", "", "No Provider"},
		{"starting", "healthy", "", "Starting"},
		{"building", "healthy", "", "Starting"},
		{"error", "healthy", "", "Error"},
		{"disabled", "healthy", "", "Disabled"},
		{"unknown", "healthy", "i2pd", "Running (i2pd)"},
		{"unknown", "starting", "", "Starting"},
		{"unknown", "unavailable", "", "Error"},
		{"unknown", "unknown", "", "Disabled"},
	} {
		if got := formatI2PStatus(test.state, test.status, test.provider); got != test.want {
			t.Errorf("formatI2PStatus(%q, %q, %q) = %q, want %q", test.state, test.status, test.provider, got, test.want)
		}
	}
	for status, want := range map[string]string{"": "Healthy", "healthy": "Healthy", "degraded": "Degraded", "unhealthy": "Unhealthy"} {
		if got := titleStatus(status); got != want {
			t.Errorf("titleStatus(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestCheckServerStatusResponses(t *testing.T) {
	t.Setenv("PORT", "")
	output, errOutput := captureStdoutAndStderr(t, func() {
		if code := checkServerStatus(); code != 1 {
			t.Errorf("status without a port = %d, want 1", code)
		}
	})
	if !strings.Contains(output, "Status: Unknown") || !strings.Contains(errOutput, "Set PORT environment variable") {
		t.Fatalf("missing-port stdout = %q, stderr = %q", output, errOutput)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if code := checkServerStatus(strconv.Itoa(closedPort)); code != 1 {
		t.Fatalf("unreachable server status = %d", code)
	}
	for _, test := range []struct {
		name            string
		discoveryStatus int
		discoveryBody   string
		healthStatus    int
		healthBody      string
		wantCode        int
		wantOutput      string
		wantStderr      string
	}{
		{name: "discovery status", discoveryStatus: http.StatusServiceUnavailable, wantCode: 1, wantOutput: "Status: Unhealthy", wantStderr: "server API discovery failed"},
		{name: "invalid discovery", discoveryStatus: http.StatusOK, discoveryBody: `{}`, wantCode: 1, wantOutput: "Status: Unhealthy", wantStderr: "server API discovery failed"},
		{name: "bad API version", discoveryStatus: http.StatusOK, discoveryBody: `{"ok":true,"data":{"api":{"current_version":"v0"}}}`, wantCode: 1, wantOutput: "Status: Unhealthy", wantStderr: "server API discovery failed"},
		{name: "health status", discoveryStatus: http.StatusOK, discoveryBody: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, healthStatus: http.StatusServiceUnavailable, wantCode: 1, wantOutput: "Status: Unhealthy", wantStderr: "HTTP 503"},
		{name: "invalid health", discoveryStatus: http.StatusOK, discoveryBody: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, healthStatus: http.StatusOK, healthBody: `{`, wantCode: 1, wantOutput: "Status: Unhealthy", wantStderr: "health response could not be decoded"},
		{name: "healthy with I2P", discoveryStatus: http.StatusOK, discoveryBody: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, healthStatus: http.StatusOK, healthBody: `{"status":"healthy","features":{"i2p":{"state":"running","provider":"i2pd","hostname":"example.b32.i2p"}}}`, wantOutput: "I2P Eepsite: Running (i2pd)"},
		{name: "restart required", discoveryStatus: http.StatusOK, discoveryBody: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, healthStatus: http.StatusOK, healthBody: `{"status":"restart_required","pending_restart":true,"restart_reason":["server.port"]}`, wantOutput: "Restart settings: server.port"},
	} {
		t.Run(test.name, func(t *testing.T) {
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/autodiscover" {
					w.WriteHeader(test.discoveryStatus)
					_, _ = io.WriteString(w, test.discoveryBody)
					return
				}
				w.WriteHeader(test.healthStatus)
				_, _ = io.WriteString(w, test.healthBody)
			}))
			defer httpServer.Close()
			port := strings.TrimPrefix(httpServer.URL, "http://127.0.0.1:")
			captured, stderr := captureStdoutAndStderr(t, func() {
				if code := checkServerStatus(port); code != test.wantCode {
					t.Errorf("server status = %d, want %d", code, test.wantCode)
				}
			})
			if !strings.Contains(captured, test.wantOutput) {
				t.Errorf("status output = %q, want substring %q", captured, test.wantOutput)
			}
			if test.wantStderr != "" && !strings.Contains(stderr, test.wantStderr) {
				t.Errorf("status stderr = %q, want substring %q", stderr, test.wantStderr)
			}
		})
	}
}

func TestSSLManagerConfigurationMapping(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close SSL configuration test database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.Cert = "server.crt"
	cfg.Server.SSL.Key = "/custom/server.key"
	cfg.Server.SSL.MinVersion = "1.3"
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Email = "ops@example.test"
	cfg.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	cfg.Server.SSL.LetsEncrypt.Staging = true
	cfg.Server.SSL.LetsEncrypt.DNSProvider = "route53"
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{
		"AWS_ACCESS_KEY_ID":   "key",
		"DNSUPDATE_TSIG_FILE": "/etc/certbot/dns.conf",
		"RFC2136_TSIG_FILE":   "legacy.conf",
	}
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("ab", 32)
	got := ToSSLManagerConfig(cfg, "/etc/zipcodes", db)
	if got.ProjectName != "zipcodes" || !got.Enabled || got.Cert != "/etc/zipcodes/ssl/server.crt" || got.Key != "/custom/server.key" || got.CertPath != "/etc/zipcodes/ssl" || got.MinVersion != "1.3" {
		t.Fatalf("SSL manager config = %#v", got)
	}
	if !got.LetsEncrypt.Enabled || got.LetsEncrypt.Email != "ops@example.test" || got.LetsEncrypt.Challenge != "dns-01" || !got.LetsEncrypt.Staging || got.LetsEncrypt.DNSProvider != "route53" || got.LetsEncrypt.DNSCredentials["AWS_ACCESS_KEY_ID"] != "key" || len(got.LetsEncrypt.EncryptionKey) != 32 {
		t.Fatalf("Let's Encrypt config = %#v", got.LetsEncrypt)
	}
	if _, exists := got.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_FILE"]; exists {
		t.Fatal("SSL provider config exposed the TSIG key file path")
	}
	if _, exists := got.LetsEncrypt.DNSCredentials["RFC2136_TSIG_FILE"]; exists {
		t.Fatal("SSL provider config exposed the legacy TSIG key file path")
	}
	validatedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := got.LetsEncrypt.OnDNSValidated(validatedAt); err != nil {
		t.Fatal(err)
	}
	if value, exists, err := db.GetAppSecret("dns_validated_at"); err != nil || !exists || value != validatedAt.Format(time.RFC3339) {
		t.Fatalf("persisted DNS validation time = %q, %t, %v", value, exists, err)
	}
	got.LetsEncrypt.OnDNSChanged()
	if _, exists, err := db.GetAppSecret("dns_validated_at"); err != nil || exists {
		t.Fatalf("DNS credential change retained validation marker: %t, %v", exists, err)
	}
	got.LetsEncrypt.OnCertificate(sslmanager.CertificateEvent{Type: "ssl.renewed", Domain: "example.test", Subject: "CN=example.test", NotAfter: validatedAt.Add(24 * time.Hour)})
}

func TestCleanupRetiredPGPKeyRetentionBoundary(t *testing.T) {
	securityDir := filepath.Join(t.TempDir(), "security")
	keyPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	if err := CleanupRetiredPGPKey(securityDir, time.Now()); err != nil {
		t.Fatalf("missing retired key cleanup: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("encrypted key"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(keyPath, now.Add(-29*24*time.Hour), now.Add(-29*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := CleanupRetiredPGPKey(securityDir, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("retired key removed before 30 days: %v", err)
	}
	if err := os.Chtimes(keyPath, now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := CleanupRetiredPGPKey(securityDir, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("expired retired key remains: %v", err)
	}
}

func TestCleanupRetiredPGPKeyPreservesNestedSymlink(t *testing.T) {
	securityDir := filepath.Join(t.TempDir(), "security")
	keyPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "retired-key")
	if err := os.WriteFile(target, []byte("encrypted key"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, keyPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := CleanupRetiredPGPKey(securityDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(keyPath)
	if err != nil {
		t.Fatalf("nested retired-key symlink was removed: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("retired-key path mode = %v, want symlink", info.Mode())
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "encrypted key" {
		t.Fatalf("retired-key target changed: %q, %v", data, err)
	}
}

func TestPrintUpdateHelp(t *testing.T) {
	output := captureStdout(t, func() { printUpdateHelp() })
	if !strings.Contains(output, "Update management:") || !strings.Contains(output, "branch <name>") {
		t.Fatalf("update help output = %q", output)
	}
	localized := captureStdout(t, func() { printUpdateHelp("es") })
	if !strings.Contains(localized, "Gestión de actualizaciones:") {
		t.Fatalf("localized update help output = %q", localized)
	}
}

func TestPrintHelpUsesConfiguredLanguageAndListsServerFlags(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	writeCurrentConfigFixture(t, configPath, "i18n:\n  default_language: es\n")
	output := captureStdout(t, func() { printHelp("", configDir) })
	for _, expected := range []string{"Uso:", "--baseurl PATH", "--debug", "--color MODE", "--lang CODE", "--shell COMMAND", "production, development, debug"} {
		if !strings.Contains(output, expected) {
			t.Errorf("configured-language help output is missing %q", expected)
		}
	}
	output = captureStdout(t, func() { printHelp("fr", configDir) })
	if !strings.Contains(output, "Utilisation :") {
		t.Fatalf("explicit --lang did not override server.yml language: %q", output)
	}
}

func TestServiceAndMaintenanceCommandHelpers(t *testing.T) {
	if err := handleServiceCommand("invalid"); err == nil || !strings.Contains(err.Error(), "unknown service command") {
		t.Fatalf("unknown service command error = %v", err)
	}
	output := captureStdout(t, func() { handleMaintenanceMode("on") })
	if !strings.Contains(output, "Maintenance mode: ON") || !strings.Contains(output, "not persisted") {
		t.Fatalf("maintenance mode output = %q", output)
	}
	output = captureStdout(t, func() { handleMaintenanceMode("off") })
	if !strings.Contains(output, "Maintenance mode: OFF") {
		t.Fatalf("maintenance mode off output = %q", output)
	}
	output = captureStdout(t, func() { handleMaintenanceMode("invalid") })
	if !strings.Contains(output, "Invalid maintenance mode") {
		t.Fatalf("invalid maintenance mode output = %q", output)
	}
	output = captureStdout(t, func() { handleMaintenanceMode("on", "es") })
	if !strings.Contains(output, "Modo de mantenimiento: ACTIVADO") || !strings.Contains(output, "no se guarda") {
		t.Fatalf("localized maintenance mode output = %q", output)
	}
}

func TestProjectMaintenanceHelpPaths(t *testing.T) {
	pgpHelp := captureStdout(t, func() {
		if err := HandlePGPMaintenance([]string{"--help"}, "", ""); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(pgpHelp, "Project OpenPGP key maintenance") || !strings.Contains(pgpHelp, "rotate") {
		t.Fatalf("PGP maintenance help = %q", pgpHelp)
	}
	securityHelp := captureStdout(t, func() {
		if err := HandleSecurityMaintenance([]string{"--help"}, "", ""); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(securityHelp, "Security report commands") || !strings.Contains(securityHelp, "list") {
		t.Fatalf("security maintenance help = %q", securityHelp)
	}
}

func TestRegisterMaintenanceTasksPersistsConfiguredSchedules(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["security_cleanup"] = config.ScheduledTaskConfig{Enabled: false}
	cfg.Server.Scheduler.Tasks["keyserver_retry"] = config.ScheduledTaskConfig{Enabled: false}
	cfg.Server.Scheduler.Tasks["update_check"] = config.ScheduledTaskConfig{Enabled: false}
	taskScheduler := scheduler.New()
	securityDir := filepath.Join(t.TempDir(), "security")
	RegisterSecurityCleanupTask(taskScheduler, db, cfg, securityDir)
	RegisterPGPKeyserverRetryTask(taskScheduler, db, cfg, securityDir)
	cfg.Server.Scheduler.Timezone = "UTC"
	RegisterSSLRenewalTask(taskScheduler, nil, nil, cfg, db)
	RegisterUpdateTask(taskScheduler, cfg, t.TempDir(), false, db, make(chan struct{}, 1))
	registered := map[string]bool{}
	for _, task := range taskScheduler.GetTasks() {
		registered[task.Name] = true
		if (task.Name == "security_cleanup" || task.Name == "keyserver_retry") && !task.Enabled {
			t.Errorf("critical task %q is disabled", task.Name)
		}
		if task.Name == "update_check" && task.Enabled {
			t.Errorf("disabled task %q is enabled", task.Name)
		}
	}
	for _, name := range []string{"security_cleanup", "keyserver_retry", "ssl_renewal"} {
		if !registered[name] {
			t.Errorf("task %q was not registered", name)
		}
	}
	if registered["update_check"] {
		t.Error("disabled update check task was registered")
	}
}

func TestRegisterEnabledUpdateTaskPersistsNextRun(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["update_check"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "0 6 * * *"}
	taskScheduler := scheduler.New()
	RegisterUpdateTask(taskScheduler, cfg, t.TempDir(), false, db, make(chan struct{}, 1))

	tasks := taskScheduler.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "update_check" || !tasks[0].Enabled {
		t.Fatalf("registered update tasks = %#v", tasks)
	}
	state, exists, err := db.GetScheduledTask("update_check")
	if err != nil || !exists || !state.Enabled || state.Schedule != "0 6 * * *" || !state.NextRun.After(time.Now()) {
		t.Fatalf("persisted update task = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestUpdateSupervisorDetectionIsSafe(t *testing.T) {
	_ = SupportsUpdateSupervisor()
}

func TestSecurityMaintenanceScheduledTasksRunWithoutOptionalKeys(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	securityDir := filepath.Join(t.TempDir(), "security")
	cfg := config.DefaultConfig()
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
	taskScheduler := scheduler.New()
	RegisterSecurityCleanupTask(taskScheduler, db, cfg, securityDir)
	RegisterPGPKeyserverRetryTask(taskScheduler, db, cfg, securityDir)
	for _, name := range []string{"security_cleanup", "keyserver_retry"} {
		if err := taskScheduler.RunNow(name); err != nil {
			t.Errorf("run %s without optional PGP key: %v", name, err)
		}
	}
}

func TestRegisterSSLRenewalTaskRecordsSkippedRenewal(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	taskScheduler := scheduler.New()
	manager := sslmanager.NewManager(sslmanager.Config{})
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Timezone = "invalid/timezone"
	RegisterSSLRenewalTask(taskScheduler, manager, nil, cfg, db)
	if err := taskScheduler.RunNow("ssl_renewal"); err != nil {
		t.Fatalf("run disabled SSL renewal task: %v", err)
	}
	state, exists, err := db.GetScheduledTask("ssl_renewal")
	if err != nil || !exists || !state.Enabled || state.Schedule != "0 3 * * *" {
		t.Fatalf("persisted SSL renewal task = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestRegisterSSLRenewalTaskUsesConfiguredSchedule(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["ssl_renewal"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "@every 10s"}
	taskScheduler := scheduler.New()
	RegisterSSLRenewalTask(taskScheduler, nil, nil, cfg, db)

	tasks := taskScheduler.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "ssl_renewal" || tasks[0].Interval != 10*time.Second || !tasks[0].Enabled {
		t.Fatalf("SSL renewal task registration = %#v", tasks)
	}
	state, exists, err := db.GetScheduledTask("ssl_renewal")
	if err != nil || !exists || !state.Enabled || state.Schedule != "@every 10s" || !state.NextRun.After(time.Now()) {
		t.Fatalf("persisted SSL renewal task = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestInitializeGeoIPContextKeepsAvailableDataAfterDownloadFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	files := &geoip.DatabaseFiles{CityIPv4DB: "city4.mmdb", CityIPv6DB: "city6.mmdb", CountryDB: "country.mmdb", ASNDB: "asn.mmdb"}
	downloaded := false
	initialized := false
	err := initializeGeoIPContextAt(ctx, "/data/security/geoip",
		func(string, bool, bool, bool) bool { return false },
		func(downloadCtx context.Context, _ string, _, _, _ bool) (*geoip.DatabaseFiles, error) {
			downloaded = true
			if !errors.Is(downloadCtx.Err(), context.Canceled) {
				t.Fatalf("download context error = %v, want cancellation", downloadCtx.Err())
			}
			return files, downloadCtx.Err()
		},
		func(string) *geoip.DatabaseFiles { return files },
		func(city4, city6, country, asn string) error {
			initialized = true
			if city4 != files.CityIPv4DB || city6 != files.CityIPv6DB || country != files.CountryDB || asn != files.ASNDB {
				t.Fatalf("available GeoIP paths = %q, %q, %q, %q", city4, city6, country, asn)
			}
			return nil
		})
	if !errors.Is(err, context.Canceled) || !downloaded || !initialized {
		t.Fatalf("initialization after canceled download = err:%v downloaded:%t initialized:%t", err, downloaded, initialized)
	}
}

func TestInitializeGeoIPLoadsAndReportsFailures(t *testing.T) {
	files := &geoip.DatabaseFiles{CityIPv4DB: "city4.mmdb", CityIPv6DB: "city6.mmdb", CountryDB: "country.mmdb", ASNDB: "asn.mmdb"}
	for _, test := range []struct {
		name          string
		exists        bool
		downloadError error
		initError     error
		wantError     string
	}{
		{name: "existing databases", exists: true},
		{name: "download missing databases", exists: false},
		{name: "download failure", exists: false, downloadError: errors.New("network unavailable"), wantError: "failed to download databases"},
		{name: "initialize failure", exists: true, initError: errors.New("invalid MMDB"), wantError: "failed to initialize GeoIP"},
	} {
		t.Run(test.name, func(t *testing.T) {
			downloaded := false
			initialized := false
			err := InitializeGeoIPAt("/data/security/geoip",
				func(directory string, city, country, asn bool) bool {
					if directory != "/data/security/geoip" || !city || !country || !asn {
						t.Fatalf("database existence check arguments = %q, %t, %t, %t", directory, city, country, asn)
					}
					return test.exists
				},
				func(directory string, city, country, asn bool) (*geoip.DatabaseFiles, error) {
					downloaded = true
					if directory != "/data/security/geoip" || !city || !country || !asn {
						t.Fatalf("database download arguments = %q, %t, %t, %t", directory, city, country, asn)
					}
					return files, test.downloadError
				},
				func(directory string) *geoip.DatabaseFiles {
					if directory != "/data/security/geoip" {
						t.Fatalf("database path directory = %q", directory)
					}
					return files
				},
				func(city4, city6, country, asn string) error {
					initialized = true
					if city4 != files.CityIPv4DB || city6 != files.CityIPv6DB || country != files.CountryDB || asn != files.ASNDB {
						t.Fatalf("database initialization paths = %q, %q, %q, %q", city4, city6, country, asn)
					}
					return test.initError
				},
			)
			if test.wantError == "" && err != nil {
				t.Fatalf("InitializeGeoIPAt() error = %v", err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("InitializeGeoIPAt() error = %v, want %q", err, test.wantError)
			}
			if downloaded != !test.exists || !initialized {
				t.Fatalf("downloaded=%t initialized=%t", downloaded, initialized)
			}
		})
	}
}
