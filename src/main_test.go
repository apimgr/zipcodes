package main

import (
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/app"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/overlay"
	"github.com/apimgr/zipcodes/src/scheduler"
)

func TestMainErrorsUseSelectedLanguage(t *testing.T) {
	cause := errors.New("bad flag")
	if got := mainErrorMessage("es", "configuration_failed", cause); got != "Error de configuración: bad flag" {
		t.Fatalf("Spanish configuration error = %q", got)
	}
	if got := mainErrorMessage("es", "application_failed", cause); got != "Error de la aplicación: bad flag" {
		t.Fatalf("Spanish application error = %q", got)
	}
}

func TestMainConfigurationErrorReturnsTwoAndPrintsHint(t *testing.T) {
	previousArgs, previousStderr := os.Args, os.Stderr
	t.Cleanup(func() { os.Args, os.Stderr = previousArgs, previousStderr })
	os.Args = []string{"zipcodes"}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	code := mainConfigurationError("es", errors.New("bad flag"))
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
	if code != 2 {
		t.Fatalf("usage exit code = %d, want 2", code)
	}
	if !strings.Contains(string(output), "Ejecute zipcodes --help") {
		t.Fatalf("usage error output = %q, want localized usage hint", output)
	}
}

func TestConnectionDispatcherSwapsServerListenersWithoutRebinding(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := app.NewConnectionDispatcher(listener)
	t.Cleanup(func() { _ = dispatcher.Close() })
	first := dispatcher.Replace()
	firstAccepted := make(chan net.Conn, 1)
	firstResult := make(chan error, 1)
	go func() {
		connection, acceptErr := first.Accept()
		if acceptErr != nil {
			firstResult <- acceptErr
			return
		}
		firstAccepted <- connection
	}()
	firstClient, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = firstClient.Close() }()
	select {
	case accepted := <-firstAccepted:
		_ = accepted.Close()
	case acceptErr := <-firstResult:
		t.Fatalf("first listener accept failed: %v", acceptErr)
	case <-time.After(time.Second):
		t.Fatal("first listener did not receive a connection")
	}

	second := dispatcher.Replace()
	secondAccepted := make(chan net.Conn, 1)
	secondResult := make(chan error, 1)
	go func() {
		connection, acceptErr := second.Accept()
		if acceptErr != nil {
			secondResult <- acceptErr
			return
		}
		secondAccepted <- connection
	}()
	secondClient, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = secondClient.Close() }()
	select {
	case accepted := <-secondAccepted:
		_ = accepted.Close()
	case acceptErr := <-secondResult:
		t.Fatalf("replacement listener accept failed: %v", acceptErr)
	case <-time.After(time.Second):
		t.Fatal("replacement listener did not receive a connection")
	}
	if err := dispatcher.Close(); err != nil {
		t.Fatalf("close dispatcher: %v", err)
	}
}

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	run()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previous
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func TestCLIHelpAndVersion(t *testing.T) {
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	os.Args = []string{"zipcodes", "--help"}
	if output := captureStdout(t, main); !strings.Contains(output, "Usage: zipcodes") {
		t.Fatalf("help output = %q", output)
	}
	flag.CommandLine = flag.NewFlagSet("renamed-server", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	os.Args = []string{"renamed-server", "--help"}
	if output := captureStdout(t, main); !strings.Contains(output, "Usage: renamed-server") {
		t.Fatalf("renamed help output = %q", output)
	}
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	os.Args = []string{"zipcodes", "--version"}
	if output := captureStdout(t, main); !strings.Contains(output, Version) {
		t.Fatalf("version output = %q", output)
	}
}

func TestMainMaintenanceModeArguments(t *testing.T) {
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })
	for _, test := range []struct {
		mode string
		want string
	}{{"on", "Maintenance mode: ON"}, {"off", "Maintenance mode: OFF"}} {
		flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
		flag.CommandLine.SetOutput(io.Discard)
		os.Args = []string{"zipcodes", "--maintenance", test.mode}
		if output := captureStdout(t, main); !strings.Contains(output, test.want) {
			t.Errorf("maintenance mode %q output = %q, want %q", test.mode, output, test.want)
		}
	}
}

func TestCommandHelpers(t *testing.T) {
	if err := handleServiceCommand("unknown"); err == nil || !strings.Contains(err.Error(), "available") {
		t.Fatalf("unknown service command error = %v", err)
	}
	serviceHelp := captureStdout(t, func() {
		if err := handleServiceCommand("--help"); err != nil {
			t.Errorf("service help returned an error: %v", err)
		}
	})
	if !strings.Contains(serviceHelp, "Service management commands") || !strings.Contains(serviceHelp, "Current status") {
		t.Fatalf("service help output = %q", serviceHelp)
	}
	for _, mode := range []string{"on", "off", "unknown"} {
		if output := captureStdout(t, func() { handleMaintenanceMode(mode) }); output == "" {
			t.Errorf("maintenance mode %q returned no output", mode)
		}
	}
	if output := captureStdout(t, printHelp); !strings.Contains(output, "Documentation:") {
		t.Fatalf("help output = %q", output)
	}
}

func TestSecurityMaintenanceSchedulers(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	configDir := t.TempDir()
	securityDir := filepath.Join(configDir, "security")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
	cleanupScheduler := scheduler.New()
	app.RegisterSecurityCleanupTask(cleanupScheduler, db, cfg, configDir)
	if err := cleanupScheduler.RunNow("security_cleanup"); err != nil {
		t.Fatalf("run security cleanup task: %v", err)
	}
	if state, exists, err := db.GetScheduledTask("security_cleanup"); err != nil || !exists || state.Schedule != "30 3 * * *" {
		t.Fatalf("security cleanup task state = %+v, exists=%t, err=%v", state, exists, err)
	}

	retryScheduler := scheduler.New()
	app.RegisterPGPKeyserverRetryTask(retryScheduler, db, cfg, configDir)
	if err := retryScheduler.RunNow("keyserver_retry"); err != nil {
		t.Fatalf("run keyserver retry without a published key: %v", err)
	}
	if state, exists, err := db.GetScheduledTask("keyserver_retry"); err != nil || !exists || state.Schedule != "@every 15m" {
		t.Fatalf("keyserver retry task state = %+v, exists=%t, err=%v", state, exists, err)
	}
}

func TestServerStatus(t *testing.T) {
	oldPort := os.Getenv("PORT")
	t.Cleanup(func() { _ = os.Setenv("PORT", oldPort) })
	if err := os.Unsetenv("PORT"); err != nil {
		t.Fatal(err)
	}
	if status := checkServerStatus(); status != 1 {
		t.Fatalf("missing PORT status = %d", status)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"api":{"current_version":"v2"}}}`)
			return
		}
		if r.URL.Path == "/api/v2/server/healthz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"healthy"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer listener.Close()
	port := strings.TrimPrefix(listener.URL, "http://127.0.0.1:")
	if port == listener.URL {
		port = strings.TrimPrefix(listener.URL, "http://")
	}
	if err := os.Setenv("PORT", port); err != nil {
		t.Fatal(err)
	}
	if status := checkServerStatus(); status != 0 {
		t.Fatalf("healthy server status = %d", status)
	}
	if status := checkServerStatus(port); status != 0 {
		t.Fatalf("healthy server status from port override = %d", status)
	}
	listener.Close()
	if status := checkServerStatus(); status != 1 {
		t.Fatalf("stopped server status = %d", status)
	}
}

func TestServerStatusPrintsI2PEepsite(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"api":{"current_version":"v1"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"healthy","features":{"i2p":{"state":"running","status":"healthy","provider":"i2pd","hostname":"example.b32.i2p"}}}`)
	}))
	defer listener.Close()
	port := strings.TrimPrefix(listener.URL, "http://127.0.0.1:")
	status := 1
	output := captureStdout(t, func() { status = checkServerStatus(port) })
	if status != 0 {
		t.Fatalf("server status = %d, output=%q", status, output)
	}
	if !strings.Contains(output, "I2P Eepsite: Running (i2pd)") || !strings.Contains(output, "Address: example.b32.i2p") {
		t.Fatalf("I2P status missing from CLI output: %q", output)
	}
}

func TestFormatI2PStatus(t *testing.T) {
	for _, test := range []struct {
		state, status, provider, want string
	}{
		{"running", "healthy", "sam", "Running (sam)"},
		{"no_provider", "disabled", "none", "No Provider"},
		{"building", "starting", "sam", "Starting"},
		{"error", "unavailable", "i2pd", "Error"},
		{"disabled", "disabled", "none", "Disabled"},
		{"", "healthy", "i2pd", "Running (i2pd)"},
	} {
		if got := formatI2PStatus(test.state, test.status, test.provider); got != test.want {
			t.Errorf("formatI2PStatus(%q, %q, %q) = %q, want %q", test.state, test.status, test.provider, got, test.want)
		}
	}
}

func TestServerStatusRejectsDiscoveryAndHealthFailures(t *testing.T) {
	for _, test := range []struct {
		name       string
		discovery  string
		discoverOK int
		health     string
		healthCode int
	}{
		{name: "invalid discovery version", discovery: `{"ok":true,"data":{"api":{"current_version":"latest"}}}`, discoverOK: http.StatusOK},
		{name: "discovery status", discovery: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, discoverOK: http.StatusServiceUnavailable},
		{name: "invalid health body", discovery: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, discoverOK: http.StatusOK, health: `{`, healthCode: http.StatusOK},
		{name: "unhealthy HTTP status", discovery: `{"ok":true,"data":{"api":{"current_version":"v1"}}}`, discoverOK: http.StatusOK, health: `{"status":"healthy"}`, healthCode: http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/autodiscover" {
					w.WriteHeader(test.discoverOK)
					_, _ = io.WriteString(w, test.discovery)
					return
				}
				w.WriteHeader(test.healthCode)
				_, _ = io.WriteString(w, test.health)
			}))
			defer listener.Close()
			port := strings.TrimPrefix(listener.URL, "http://127.0.0.1:")
			if status := checkServerStatus(port); status != 1 {
				t.Fatalf("unhealthy server status = %d", status)
			}
		})
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"api":{"current_version":"v2"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"degraded","pending_restart":true,"restart_reason":["server.port"]}`)
	}))
	defer listener.Close()
	port := strings.TrimPrefix(listener.URL, "http://127.0.0.1:")
	if status := checkServerStatus(port); status != 0 {
		t.Fatalf("pending-restart server status = %d", status)
	}
}

func TestFirstNoticePersistsVersionChanges(t *testing.T) {
	directory := t.TempDir()
	if !app.FirstNotice(directory, "1.0.0") {
		t.Fatal("first version was not reported")
	}
	if app.FirstNotice(directory, "1.0.0") {
		t.Fatal("same version was reported twice")
	}
	if !app.FirstNotice(directory, "1.1.0") {
		t.Fatal("new version was not reported")
	}
	data, err := os.ReadFile(filepath.Join(directory, "update", "notified-version"))
	if err != nil || strings.TrimSpace(string(data)) != "1.1.0" {
		t.Fatalf("stored notice version = %q, err=%v", data, err)
	}
}

func TestRuntimeConfigurationHelpers(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Secrets.Server.Token = "owner-secret"
	cfg.Secrets.Server.Security.EncryptionKey = "key-secret"
	cfg.Secrets.Server.Notifications.Email.SMTP.Password = "smtp-secret"
	cfg.Secrets.Server.Backup.EncryptionPassword = "backup-secret"
	cfg.Secrets.Server.Database.Token = "database-secret"
	message := "owner-secret key-secret smtp-secret backup-secret database-secret"
	redacted := app.RedactNotificationError(message, cfg)
	if strings.Contains(redacted, "secret") || strings.Count(redacted, "[redacted]") != 5 {
		t.Fatalf("redacted notification = %q", redacted)
	}
	if got := app.RedactNotificationError("unchanged", nil); got != "unchanged" {
		t.Fatalf("nil config redaction = %q", got)
	}

	oldDomain := os.Getenv("DOMAIN")
	t.Cleanup(func() { _ = os.Setenv("DOMAIN", oldDomain) })
	if err := os.Setenv("DOMAIN", " example.test.,EXAMPLE.test, second.test "); err != nil {
		t.Fatal(err)
	}
	if got := app.ResolvedSSLDomains(nil); strings.Join(got, ",") != "example.test,second.test" {
		t.Fatalf("resolved SSL domains = %v", got)
	}
	if err := os.Unsetenv("DOMAIN"); err != nil {
		t.Fatal(err)
	}
	if got := app.ResolvedSSLDomains([]string{" configured.test. "}); strings.Join(got, ",") != "configured.test" {
		t.Fatalf("configured SSL domains = %v", got)
	}

	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.Cert = "cert.pem"
	cfg.Server.SSL.Key = "/etc/ssl/key.pem"
	cfg.Server.SSL.MinVersion = "1.3"
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Email = "ops@example.test"
	cfg.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	cfg.Server.SSL.LetsEncrypt.DNSProvider = "cloudflare"
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"token": "credential"}
	sslCfg := app.ToSSLManagerConfig(cfg, "/srv/config", nil)
	if !sslCfg.Enabled || sslCfg.Cert != "/srv/config/ssl/cert.pem" || sslCfg.Key != "/etc/ssl/key.pem" || sslCfg.CertPath != "/srv/config/ssl" || sslCfg.MinVersion != "1.3" {
		t.Fatalf("SSL paths/config = %#v", sslCfg)
	}
	if !sslCfg.LetsEncrypt.Enabled || sslCfg.LetsEncrypt.Email != "ops@example.test" || sslCfg.LetsEncrypt.DNSCredentials["token"] != "credential" {
		t.Fatalf("Let's Encrypt config = %#v", sslCfg.LetsEncrypt)
	}
}

func TestSchedulingAndVersionHelpers(t *testing.T) {
	location, err := time.LoadLocation("UTC")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		after time.Time
		want  time.Time
	}{
		{name: "before daily time", after: time.Date(2026, 11, 23, 2, 0, 0, 0, location), want: time.Date(2026, 11, 23, 3, 0, 0, 0, location)},
		{name: "after daily time", after: time.Date(2026, 11, 23, 3, 0, 0, 0, location), want: time.Date(2026, 11, 24, 3, 0, 0, 0, location)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := app.NextDailyRun(test.after, location); !got.Equal(test.want) {
				t.Fatalf("app.NextDailyRun() = %s, want %s", got, test.want)
			}
			if got := app.NextDailyRunAt(test.after, 3, 0); !got.Equal(test.want) {
				t.Fatalf("app.NextDailyRunAt() = %s, want %s", got, test.want)
			}
		})
	}
	weekStart := time.Date(2026, 11, 23, 3, 0, 0, 0, location)
	if got := app.NextGeoIPRun(weekStart, "weekly", time.Hour); !got.Equal(time.Date(2026, 11, 29, 3, 0, 0, 0, location)) {
		t.Fatalf("weekly GeoIP run = %s", got)
	}
	if got := app.NextGeoIPRun(weekStart, "daily", time.Hour); !got.Equal(weekStart.Add(time.Hour)) {
		t.Fatalf("interval GeoIP run = %s", got)
	}
	if got := app.NextDailyRunIn(weekStart, 4, 30, "not/a-timezone"); !got.Equal(weekStart.Add(90 * time.Minute)) {
		t.Fatalf("fallback-zone daily run = %s", got)
	}
	for _, test := range []struct {
		value    string
		fallback time.Duration
		want     time.Duration
	}{{"2h", time.Minute, 2 * time.Hour}, {"0s", time.Minute, time.Minute}, {"bad", time.Minute, time.Minute}} {
		if got := app.ParseConfigDuration(test.value, test.fallback); got != test.want {
			t.Errorf("app.ParseConfigDuration(%q) = %s, want %s", test.value, got, test.want)
		}
	}
	for _, test := range []struct{ input, want string }{{"", "Healthy"}, {"healthy", "Healthy"}, {"degraded", "Degraded"}} {
		if got := titleStatus(test.input); got != test.want {
			t.Errorf("titleStatus(%q) = %q, want %q", test.input, got, test.want)
		}
	}
	previousEpoch := BuildEpoch
	t.Cleanup(func() { BuildEpoch = previousEpoch })
	BuildEpoch = "0"
	if got := buildTime(); got != "N/A" {
		t.Fatalf("unset build time = %q", got)
	}
	BuildEpoch = "1795410000"
	if got := buildTime(); got != time.Unix(1795410000, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("configured build time = %q", got)
	}
}

func TestRedactNotificationError(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Secrets.Server.Token = "operator-token"
	cfg.Secrets.Server.Security.EncryptionKey = "encryption-key"
	cfg.Secrets.Server.Notifications.Email.SMTP.Password = "smtp-password"
	cfg.Secrets.Server.Backup.EncryptionPassword = "backup-password"
	cfg.Secrets.Server.Database.Token = "database-token"
	message := "operator-token encryption-key smtp-password backup-password database-token"
	got := app.RedactNotificationError(message, cfg)
	if strings.Contains(got, "operator-token") || strings.Contains(got, "encryption-key") || strings.Contains(got, "smtp-password") || strings.Contains(got, "backup-password") || strings.Contains(got, "database-token") {
		t.Fatalf("secret leaked in notification error: %q", got)
	}
	if count := strings.Count(got, "[redacted]"); count != 5 {
		t.Fatalf("redaction markers = %d, want 5: %q", count, got)
	}
	if got := app.RedactNotificationError("unchanged", nil); got != "unchanged" {
		t.Fatalf("nil configuration changed error: %q", got)
	}
}

func TestCleanupRetiredPGPKeyAfterThirtyDays(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "security", "pgp.priv.old.asc.enc")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("encrypted-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, now.Add(-29*24*time.Hour), now.Add(-29*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := app.CleanupRetiredPGPKey(configDir, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("retired key removed before 30 days: %v", err)
	}
	if err := os.Chtimes(path, now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := app.CleanupRetiredPGPKey(configDir, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired retired key still exists: %v", err)
	}
}

func TestResolvedSSLDomains(t *testing.T) {
	t.Setenv("DOMAIN", " EXAMPLE.com.,example.com, second.example ")
	got := app.ResolvedSSLDomains(nil)
	want := []string{"EXAMPLE.com", "second.example"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("resolved domains = %#v, want %#v", got, want)
	}
	t.Setenv("DOMAIN", " ")
	got = app.ResolvedSSLDomains([]string{" first.example.", " ", "SECOND.example "})
	want = []string{"first.example", "SECOND.example"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("configured domains = %#v, want %#v", got, want)
	}
}

func TestParseConfigDuration(t *testing.T) {
	for _, test := range []struct {
		name     string
		value    string
		fallback time.Duration
		want     time.Duration
	}{
		{name: "valid", value: "30s", fallback: time.Minute, want: 30 * time.Second},
		{name: "invalid", value: "invalid", fallback: time.Minute, want: time.Minute},
		{name: "zero", value: "0s", fallback: time.Minute, want: time.Minute},
		{name: "negative", value: "-1s", fallback: time.Minute, want: time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := app.ParseConfigDuration(test.value, test.fallback); got != test.want {
				t.Fatalf("app.ParseConfigDuration(%q) = %s, want %s", test.value, got, test.want)
			}
		})
	}
}

func TestResolveI2PEnabledPrecedence(t *testing.T) {
	for _, test := range []struct {
		name         string
		configured   bool
		flagProvided bool
		flagEnabled  bool
		envValue     string
		envSet       bool
		want         bool
		wantErr      bool
	}{
		{name: "explicit false flag overrides environment true", configured: true, flagProvided: true, envValue: "true", envSet: true, want: false},
		{name: "explicit true flag overrides environment false", configured: false, flagProvided: true, flagEnabled: true, envValue: "false", envSet: true, want: true},
		{name: "environment overrides configured value", configured: false, envValue: "true", envSet: true, want: true},
		{name: "configuration applies when environment is unset", configured: true, want: true},
		{name: "invalid environment uses configured default", configured: true, envValue: "sometimes", envSet: true, want: true},
		{name: "invalid environment defaults disabled", envValue: "sometimes", envSet: true, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveI2PEnabled(test.configured, test.flagProvided, test.flagEnabled, test.envValue, test.envSet)
			if (err != nil) != test.wantErr {
				t.Fatalf("resolveI2PEnabled() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("resolveI2PEnabled() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestBooleanFlagUsesSharedParser(t *testing.T) {
	flag := &booleanFlag{}
	if err := flag.Set("oui"); err != nil || !flag.value {
		t.Fatalf("boolean flag truthy value = %t, %v", flag.value, err)
	}
	if err := flag.Set("nein"); err != nil || flag.value {
		t.Fatalf("boolean flag falsy value = %t, %v", flag.value, err)
	}
	if err := flag.Set("sometimes"); err == nil {
		t.Fatal("boolean flag accepted an invalid value")
	}
}

func TestNormalizeServerBooleanArgs(t *testing.T) {
	got := normalizeServerBooleanArgs([]string{"--debug", "oui", "--include-data", "no", "--i2p"})
	want := []string{"--debug=oui", "--include-data=no", "--i2p"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized boolean args = %#v, want %#v", got, want)
	}
}

func TestTorConfigFromConfig(t *testing.T) {
	input := config.TorConfig{
		Binary: "/usr/bin/tor", StartupTimeout: 60, BootstrapTimeout: 180, UseNetwork: true,
		MaxCircuits: 40, CircuitTimeout: 70, SafeLogging: true, MaxStreamsPerCircuit: 120,
		CloseCircuitOnStreamLimit: true, BandwidthRate: "2 MB", BandwidthBurst: "4 MB",
		MaxMonthlyBandwidth: "200 GB", NumIntroPoints: 5, VirtualPort: 8080,
	}
	want := overlay.TorConfig{
		Binary: "/usr/bin/tor", StartupTimeout: 60, BootstrapTimeout: 180, UseNetwork: true,
		MaxCircuits: 40, CircuitTimeout: 70, SafeLogging: true, MaxStreamsPerCircuit: 120,
		CloseCircuitOnStreamLimit: true, BandwidthRate: "2 MB", BandwidthBurst: "4 MB",
		MaxMonthlyBandwidth: "200 GB", NumIntroPoints: 5, VirtualPort: 8080,
	}
	if got := app.TorConfigFromConfig(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("app.TorConfigFromConfig() = %#v, want %#v", got, want)
	}
}
