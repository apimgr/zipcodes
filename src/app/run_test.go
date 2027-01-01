package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/data"
	"github.com/apimgr/zipcodes/src/database"
)

func minimalRuntimeZipcodeData() []byte {
	return []byte(`[{"zip":"12345","state":"NY","state_full":"New York","city":"Example","county":"Example","zip_code":12345,"latitude":0,"longitude":0,"timezone":"America/New_York","area_codes":[]}]`)
}

func ensureCurrentRuntimeDatabase(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EnsureSpecVersion(config.SpecVersion); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRunServesAndShutsDownOnContextCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	runResult := make(chan error, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ready")
	})}
	go func() {
		runResult <- run(ctx, RunConfig{Handler: server.Handler, Listener: listener, Ready: ready})
	}()
	select {
	case address := <-ready:
		if address.String() != listener.Addr().String() {
			t.Fatalf("ready address = %q, want %q", address, listener.Addr())
		}
	case err := <-runResult:
		t.Fatalf("run returned before ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not become ready")
	}
	response, err := http.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != "ready" {
		t.Fatalf("response = %d %q", response.StatusCode, body)
	}
	cancel()
	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("run shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after cancellation")
	}
}

func TestApplyBaseURLOverride(t *testing.T) {
	cfg := config.DefaultConfig()
	if err := applyBaseURLOverride(cfg, "/mounted/api/", true); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BaseURL != "/mounted/api" {
		t.Fatalf("base URL override = %q", cfg.Server.BaseURL)
	}
	if err := applyBaseURLOverride(cfg, "/ignored", false); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BaseURL != "/mounted/api" {
		t.Fatalf("base URL changed without an explicit flag: %q", cfg.Server.BaseURL)
	}
	if err := applyBaseURLOverride(cfg, "/../unsafe", true); err == nil {
		t.Fatal("unsafe base URL override was accepted")
	}
}

func TestRunRequiresApplicationConfiguration(t *testing.T) {
	if err := run(context.Background(), RunConfig{}); err == nil {
		t.Fatal("Run accepted a missing application configuration")
	}
}

func TestRunClassifiesUnavailableConfigDirectoryAsExit78(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config")
	if err := os.WriteFile(configPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), RunConfig{
		ApplicationConfig: config.DefaultConfig(),
		ConfigDir:         configPath,
		ConfigPath:        filepath.Join(configPath, "server.yml"),
		DataDir:           filepath.Join(root, "data"),
	})
	var startupErr StartupError
	if !errors.As(err, &startupErr) {
		t.Fatalf("run error = %v, want StartupError", err)
	}
	if startupErr.Code != 78 {
		t.Fatalf("startup exit code = %d for %v, want 78", startupErr.Code, err)
	}
	if !strings.Contains(startupErr.Error(), configPath) || !strings.Contains(startupErr.Error(), "not a directory") {
		t.Fatalf("startup error = %q, want the unavailable config path and type", startupErr.Error())
	}
}

func TestConfiguredLogLevelUsesConfigAndRuntimeMode(t *testing.T) {
	for _, test := range []struct {
		name          string
		mode          string
		configured    string
		debugEnv      string
		debugProvided bool
		debugValue    bool
		want          string
	}{
		{name: "configured level", mode: "production", configured: "warn", want: "warn"},
		{name: "development default", mode: "development", want: "debug"},
		{name: "production default", mode: "production", want: "info"},
		{name: "explicit debug flag wins over false environment", mode: "production", debugEnv: "false", debugProvided: true, debugValue: true, want: "debug"},
		{name: "explicit false debug flag wins over true environment", mode: "production", debugEnv: "true", debugProvided: true, debugValue: false, want: "info"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DEBUG", test.debugEnv)
			cfg := config.DefaultConfig()
			cfg.Server.Mode = test.mode
			cfg.Server.Logs.Level = test.configured
			got := configuredLogLevel(cfg, RunConfig{DebugFlagProvided: test.debugProvided, DebugFlagValue: test.debugValue})
			if got != test.want {
				t.Fatalf("configuredLogLevel() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRunDispatchesFromLoadedProcessConfiguration(t *testing.T) {
	previousArgs, previousFlags := os.Args, flag.CommandLine
	t.Cleanup(func() {
		os.Args = previousArgs
		flag.CommandLine = previousFlags
	})
	arguments := []string{"--config", t.TempDir(), "--help"}
	configuration, err := config.Load(arguments)
	if err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"zipcodes"}, arguments...)
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	if err := Run(context.Background(), configuration); err != nil {
		t.Fatalf("Run() with --help returned %v", err)
	}
}

func TestRunImmediateHelpDoesNotReadUnsafeConfigPath(t *testing.T) {
	previousArgs, previousFlags := os.Args, flag.CommandLine
	t.Cleanup(func() {
		os.Args, flag.CommandLine = previousArgs, previousFlags
	})
	arguments := []string{"--config", "../outside", "--help"}
	configuration, err := config.Load(arguments)
	if err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"zipcodes"}, arguments...)
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	if err := Run(context.Background(), configuration); err != nil {
		t.Fatalf("Run() with immediate help and unsafe config path returned %v", err)
	}
}

func TestRunImmediateCommandHelpIgnoresUnsafeConfigPath(t *testing.T) {
	previousArgs, previousFlags := os.Args, flag.CommandLine
	t.Cleanup(func() {
		os.Args, flag.CommandLine = previousArgs, previousFlags
	})
	for _, arguments := range [][]string{
		{"--config", "../outside", "--service=--help"},
		{"--config", "../outside", "--maintenance=--help"},
		{"--config", "../outside", "--update", "help"},
	} {
		configuration, err := config.Load(arguments)
		if err != nil {
			t.Fatalf("config.Load(%v): %v", arguments, err)
		}
		os.Args = append([]string{"zipcodes"}, arguments...)
		flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
		flag.CommandLine.SetOutput(io.Discard)
		if err := Run(context.Background(), configuration); err != nil {
			t.Errorf("Run(%v): %v", arguments, err)
		}
	}
}

func TestRunRuntimeDegradesAfterPGPLockFailure(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pgpPath := filepath.Join(configDir, "security")
	if err := os.Mkdir(pgpPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(pgpPath, ".pgp.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	testPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMTP_HOST", "")
	databaseDir := filepath.Join(root, "database")
	t.Setenv("DATABASE_DIR", databaseDir)
	databasePath := filepath.Join(databaseDir, "server.db")
	ensureCurrentRuntimeDatabase(t, databasePath)
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), "server: {}\ndb:\n  driver: sqlite\n  url: "+databasePath+"\n")
	cfg := config.DefaultConfig()
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Port = testPort
	cfg.Server.Notifications.Email.SMTP.Host = ""
	oldKey := []byte(strings.Repeat("\x00", 32))
	newKey := []byte("abcdef0123456789abcdef0123456789")
	cfg.Secrets.Server.Security.EncryptionKey = hex.EncodeToString(oldKey)
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if _, err := config.StageAtRestEncryptionKey(secretsPath, newKey); err != nil {
		t.Fatal(err)
	}
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = false
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData := minimalRuntimeZipcodeData()
	backupPath := filepath.Join(root, "backups-not-a-directory")
	if err := os.WriteFile(backupPath, []byte("unavailable backup path"), 0o600); err != nil {
		t.Fatal(err)
	}
	logsPath := filepath.Join(root, "logs")
	if err := os.MkdirAll(logsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	staleLogPath := filepath.Join(logsPath, "stale.log")
	if err := os.WriteFile(staleLogPath, []byte("old log"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staleLogPath, 0o666); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(root, "cache")
	if err := os.MkdirAll(cachePath, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan net.Addr, 1)
	runResult := make(chan error, 1)
	go func() {
		runResult <- run(ctx, RunConfig{
			ApplicationConfig: cfg,
			ConfigPath:        filepath.Join(configDir, "server.yml"),
			ConfigDir:         configDir,
			DataDir:           filepath.Join(root, "data"),
			LogsDir:           logsPath,
			CacheDir:          cachePath,
			BackupDir:         backupPath,
			PIDFile:           filepath.Join(root, "custom.pid"),
			AddressOverride:   "127.0.0.1",
			PortOverride:      testPort,
			Version:           "test",
			CommitID:          "test",
			BuildDate:         "2026-01-01T00:00:00Z",
			ZipcodeData:       zipcodeData,
			InitializeGeoIP:   func(string) error { return nil },
			Listen: func(network, address string) (net.Listener, error) {
				listener, listenErr := net.Listen(network, address)
				if listenErr == nil {
					ready <- listener.Addr()
				}
				return listener, listenErr
			},
		})
	}()
	var address net.Addr
	select {
	case address = <-ready:
	case err := <-runResult:
		cancel()
		t.Fatalf("runtime returned before the listener became ready: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("runtime did not bind its listener")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	var response *http.Response
	for deadline := time.Now().Add(30 * time.Second); ; {
		response, err = client.Get("http://" + address.String() + "/api/v1/server/healthz.txt")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("request health after PGP startup failure: %v", err)
		}
		select {
		case runErr := <-runResult:
			cancel()
			t.Fatalf("runtime returned before health was available: %v", runErr)
		case <-time.After(100 * time.Millisecond):
		}
	}
	healthBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		cancel()
		t.Fatalf("read health response after PGP startup failure: %v", err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), "status: degraded") {
		cancel()
		t.Fatalf("health response after PGP startup failure = %d %q, want HTTP 200 degraded", response.StatusCode, healthBody)
	}
	if info, err := os.Stat(staleLogPath); err != nil || info.Mode().Perm() != 0o600 {
		cancel()
		t.Fatalf("user-mode startup left stale log permissions unchanged: info=%v err=%v", info, err)
	}
	if !strings.Contains(string(healthBody), "checks.security_secrets: degraded") {
		cancel()
		t.Fatalf("health response did not expose the PGP startup failure: %q", healthBody)
	}
	cancel()
	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("runtime shutdown after PGP startup failure: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not shut down after cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "custom.pid")); !os.IsNotExist(err) {
		t.Fatalf("disabled PID file exists or could not be inspected: %v", err)
	}
	if cfg.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatalf("PGP lock failure skipped at-rest key recovery: got %q", cfg.Secrets.Server.Security.EncryptionKey)
	}
	if _, err := os.Stat(secretsPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("staged at-rest key remained after PGP lock failure: %v", err)
	}
	if info, err := os.Stat(backupPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("unwritable backup path prevented startup or was modified: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(logsPath); err != nil || !info.IsDir() {
		t.Fatalf("log directory was not preserved: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(cachePath); err != nil || !info.IsDir() {
		t.Fatalf("cache directory was not preserved: info=%v err=%v", info, err)
	}
}

func TestRunRuntimeDegradesAfterHMACRotationFailure(t *testing.T) {
	root := t.TempDir()
	databaseDir := filepath.Join(root, "database")
	if err := os.MkdirAll(databaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EnsureSpecVersion(config.SpecVersion); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	secrets, err := db.InitializeProjectSecrets()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	triggerDB, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	oldUpdatedAt := time.Now().UTC().Add(-181 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := triggerDB.Exec(`UPDATE app_secrets SET updated_at=? WHERE name='csrf_token_secret'`, oldUpdatedAt); err != nil {
		_ = triggerDB.Close()
		t.Fatal(err)
	}
	if _, err := triggerDB.Exec(`CREATE TRIGGER fail_startup_csrf_rotation BEFORE UPDATE ON app_secrets WHEN OLD.name='csrf_token_secret' BEGIN SELECT RAISE(ABORT, 'injected startup rotation failure'); END`); err != nil {
		_ = triggerDB.Close()
		t.Fatal(err)
	}
	if err := triggerDB.Close(); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), "server: {}\ndb:\n  driver: sqlite\n  url: "+databasePath+"\n")
	testPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DATABASE_DIR", databaseDir)
	cfg := config.DefaultConfig()
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Port = testPort
	cfg.Server.Notifications.Email.SMTP.Host = ""
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = false
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData := minimalRuntimeZipcodeData()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	runResult := make(chan error, 1)
	go func() {
		runResult <- run(ctx, RunConfig{
			ApplicationConfig: cfg,
			ConfigPath:        filepath.Join(configDir, "server.yml"),
			ConfigDir:         configDir,
			DataDir:           filepath.Join(root, "data"),
			LogsDir:           filepath.Join(root, "logs"),
			CacheDir:          filepath.Join(root, "cache"),
			BackupDir:         filepath.Join(root, "backup"),
			AddressOverride:   "127.0.0.1",
			PortOverride:      testPort,
			Version:           "test",
			CommitID:          "test",
			BuildDate:         "2026-01-01T00:00:00Z",
			ZipcodeData:       zipcodeData,
			InitializeGeoIP:   func(string) error { return nil },
			Listen: func(network, address string) (net.Listener, error) {
				listener, listenErr := net.Listen(network, address)
				if listenErr == nil {
					ready <- listener.Addr()
				}
				return listener, listenErr
			},
		})
	}()
	var address net.Addr
	select {
	case address = <-ready:
	case runErr := <-runResult:
		t.Fatalf("runtime returned before listener became ready after HMAC rotation failure: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("runtime did not bind its listener after HMAC rotation failure")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + address.String() + "/api/v1/server/healthz.txt")
	if err != nil {
		t.Fatalf("request health after HMAC rotation failure: %v", err)
	}
	healthBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read health after HMAC rotation failure: %v", err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), "status: degraded") || !strings.Contains(string(healthBody), "checks.security_secrets: degraded") {
		t.Fatalf("health after HMAC rotation failure = %d %q, want HTTP 200 with degraded security_secrets", response.StatusCode, healthBody)
	}
	cancel()
	select {
	case runErr := <-runResult:
		if runErr != nil {
			t.Fatalf("runtime shutdown after HMAC rotation failure: %v", runErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not shut down after HMAC rotation failure")
	}
	db, err = database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	current, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil || !found || current != base64.StdEncoding.EncodeToString(secrets["csrf_token_secret"]) {
		t.Fatalf("failed startup rotation changed current CSRF secret: found=%t err=%v", found, err)
	}
	if _, found, err := db.GetAppSecret("csrf_token_secret_previous"); err != nil || found {
		t.Fatalf("failed startup rotation left a previous CSRF secret: found=%t err=%v", found, err)
	}
}

func TestRunRuntimeDegradesAfterInvalidAtRestEncryptionKey(t *testing.T) {
	root := t.TempDir()
	testPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMTP_HOST", "")
	databaseDir := filepath.Join(root, "database")
	t.Setenv("DATABASE_DIR", databaseDir)
	databasePath := filepath.Join(databaseDir, "server.db")
	ensureCurrentRuntimeDatabase(t, databasePath)
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), "server:\n  port: "+testPort+"\ndb:\n  driver: sqlite\n  url: "+databasePath+"\n")
	cfg := config.DefaultConfig()
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Port = testPort
	cfg.Server.Notifications.Email.SMTP.Host = ""
	cfg.Secrets.Server.Security.EncryptionKey = "invalid-at-rest-key"
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = false
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData := minimalRuntimeZipcodeData()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	runResult := make(chan error, 1)
	go func() {
		runResult <- run(ctx, RunConfig{
			ApplicationConfig: cfg,
			ConfigPath:        filepath.Join(configDir, "server.yml"),
			ConfigDir:         configDir,
			DataDir:           filepath.Join(root, "data"),
			LogsDir:           filepath.Join(root, "logs"),
			CacheDir:          filepath.Join(root, "cache"),
			BackupDir:         filepath.Join(root, "backup"),
			AddressOverride:   "127.0.0.1",
			PortOverride:      testPort,
			Version:           "test",
			CommitID:          "test",
			BuildDate:         "2026-01-01T00:00:00Z",
			ZipcodeData:       zipcodeData,
			InitializeGeoIP:   func(string) error { return nil },
			Listen: func(network, address string) (net.Listener, error) {
				listener, listenErr := net.Listen(network, address)
				if listenErr == nil {
					ready <- listener.Addr()
				}
				return listener, listenErr
			},
		})
	}()
	var address net.Addr
	select {
	case address = <-ready:
	case runErr := <-runResult:
		t.Fatalf("runtime returned before listener became ready with an invalid at-rest key: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("runtime did not bind its listener with an invalid at-rest key")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + address.String() + "/api/v1/server/healthz.txt")
	if err != nil {
		t.Fatalf("request health with an invalid at-rest key: %v", err)
	}
	healthBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read health with an invalid at-rest key: %v", err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), "status: degraded") || !strings.Contains(string(healthBody), "checks.security_secrets: degraded") {
		t.Fatalf("health with an invalid at-rest key = %d %q, want HTTP 200 with degraded security_secrets", response.StatusCode, healthBody)
	}
	cancel()
	select {
	case runErr := <-runResult:
		if runErr != nil {
			t.Fatalf("runtime shutdown after invalid at-rest key: %v", runErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not shut down after cancellation")
	}
}

func TestRunRuntimeKeepsUnparseableSecretsUnavailable(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	writeCurrentConfigFixture(t, configPath, "db:\n  driver: sqlite\n")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secretsContents := []byte("server:\n  token: [unparseable-secret-value\n")
	if err := os.WriteFile(secretsPath, secretsContents, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Secrets.Unavailable {
		t.Fatalf("malformed secrets file did not load as unavailable: %#v", cfg.Secrets)
	}
	rootPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Port = rootPort
	cfg.Server.Notifications.Email.SMTP.Host = ""
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = false
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData := minimalRuntimeZipcodeData()
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DATABASE_DIR", filepath.Join(root, "database"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	runResult := make(chan error, 1)
	go func() {
		runResult <- run(ctx, RunConfig{
			ApplicationConfig: cfg,
			ConfigPath:        configPath,
			ConfigDir:         configDir,
			DataDir:           filepath.Join(root, "data"),
			LogsDir:           filepath.Join(root, "logs"),
			CacheDir:          filepath.Join(root, "cache"),
			BackupDir:         filepath.Join(root, "backup"),
			AddressOverride:   "127.0.0.1",
			PortOverride:      rootPort,
			Version:           "test",
			CommitID:          "test",
			BuildDate:         "2026-01-01T00:00:00Z",
			ZipcodeData:       zipcodeData,
			InitializeGeoIP:   func(string) error { return nil },
			Listen: func(network, address string) (net.Listener, error) {
				listener, listenErr := net.Listen(network, address)
				if listenErr == nil {
					ready <- listener.Addr()
				}
				return listener, listenErr
			},
		})
	}()
	var address net.Addr
	select {
	case address = <-ready:
	case runErr := <-runResult:
		t.Fatalf("runtime returned before listener became ready with unparseable secrets: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("runtime did not bind its listener with unparseable secrets")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + address.String() + "/api/v1/server/healthz.txt")
	if err != nil {
		t.Fatalf("request health with unparseable secrets: %v", err)
	}
	healthBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read health with unparseable secrets: %v", err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), "status: degraded") || !strings.Contains(string(healthBody), "secrets_unreadable") {
		t.Fatalf("health with unparseable secrets = %d %q, want HTTP 200 degraded with secrets_unreadable", response.StatusCode, healthBody)
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+address.String()+"/api/v1/server/auth/check", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
	response, err = client.Do(request)
	if err != nil {
		t.Fatalf("request operator auth with unparseable secrets: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("operator auth with unparseable secrets returned %d, want %d", response.StatusCode, http.StatusUnauthorized)
	}
	actualSecrets, err := os.ReadFile(secretsPath)
	if err != nil || !bytes.Equal(actualSecrets, secretsContents) {
		t.Fatalf("unparseable secrets file changed during startup: err=%v", err)
	}
	cancel()
	select {
	case runErr := <-runResult:
		if runErr != nil {
			t.Fatalf("runtime shutdown with unparseable secrets: %v", runErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not shut down after cancellation")
	}
	actualSecrets, err = os.ReadFile(secretsPath)
	if err != nil || !bytes.Equal(actualSecrets, secretsContents) {
		t.Fatalf("unparseable secrets file changed after shutdown: err=%v", err)
	}
}

func TestRunRuntimeContinuesAfterOneUnprivilegedListenerBindFails(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DOMAIN", "zipcodes.example")
	t.Setenv("DATABASE_DIR", filepath.Join(root, "database"))
	cfg := config.DefaultConfig()
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Notifications.Email.SMTP.Host = ""
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Challenge = "http-01"
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = false
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData, err := data.ReadFile("zipcodes.json")
	if err != nil {
		t.Fatal(err)
	}
	listenCalls := 0
	var survivingListener net.Listener
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = run(ctx, RunConfig{
		ApplicationConfig: cfg,
		ConfigPath:        filepath.Join(root, "config", "server.yml"),
		ConfigDir:         filepath.Join(root, "config"),
		DataDir:           filepath.Join(root, "data"),
		LogsDir:           filepath.Join(root, "logs"),
		CacheDir:          filepath.Join(root, "cache"),
		BackupDir:         filepath.Join(root, "backups"),
		AddressOverride:   "127.0.0.1",
		PortOverride:      "8000,8001",
		Version:           "test",
		CommitID:          "test",
		BuildDate:         "2026-01-01T00:00:00Z",
		ZipcodeData:       zipcodeData,
		Listen: func(network, address string) (net.Listener, error) {
			listenCalls++
			if listenCalls == 1 {
				return nil, errors.New("first configured port is occupied")
			}
			listener, err := net.Listen(network, "127.0.0.1:0")
			survivingListener = listener
			return listener, err
		},
	})
	if err != nil {
		t.Fatalf("runtime failed although a listener was bound: %v", err)
	}
	if listenCalls != 2 || survivingListener == nil {
		t.Fatalf("listener attempts=%d, surviving listener=%v; want two attempts and one active listener", listenCalls, survivingListener)
	}
}

func TestRunDoesNotDowngradeUnavailableHTTPSListener(t *testing.T) {
	tests := []struct {
		name         string
		ports        string
		wantBinds    int
		wantRunError bool
	}{
		{name: "dual-port keeps HTTP and omits HTTPS", ports: "8000,8001", wantBinds: 1},
		{name: "HTTPS-only has no plaintext listener", ports: "443", wantRunError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("SMTP_HOST", "")
			t.Setenv("DATABASE_DIR", filepath.Join(root, "database"))
			cfg := config.DefaultConfig()
			cfg.Tor.Binary = filepath.Join(root, "missing-tor")
			cfg.I2P.Enabled = false
			cfg.Server.PIDFile = false
			cfg.Server.Port = test.ports
			cfg.Server.FQDN = "zipcodes.example"
			cfg.Server.SSL.Enabled = true
			cfg.Server.Notifications.Email.SMTP.Host = ""
			cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
			for name, task := range cfg.Server.Scheduler.Tasks {
				task.Enabled = false
				cfg.Server.Scheduler.Tasks[name] = task
			}
			zipcodeData, err := data.ReadFile("zipcodes.json")
			if err != nil {
				t.Fatal(err)
			}
			binds := 0
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err = run(ctx, RunConfig{
				ApplicationConfig: cfg,
				ConfigPath:        filepath.Join(root, "config", "server.yml"),
				ConfigDir:         filepath.Join(root, "config"),
				DataDir:           filepath.Join(root, "data"),
				LogsDir:           filepath.Join(root, "logs"),
				CacheDir:          filepath.Join(root, "cache"),
				BackupDir:         filepath.Join(root, "backups"),
				AddressOverride:   "127.0.0.1",
				PortOverride:      test.ports,
				Version:           "test",
				CommitID:          "test",
				BuildEpoch:        "0",
				ZipcodeData:       zipcodeData,
				Listen: func(network, _ string) (net.Listener, error) {
					binds++
					return net.Listen(network, "127.0.0.1:0")
				},
			})
			if (err != nil) != test.wantRunError {
				t.Fatalf("run error = %v, want error %t", err, test.wantRunError)
			}
			if binds != test.wantBinds {
				t.Fatalf("listener bind calls = %d, want %d", binds, test.wantBinds)
			}
		})
	}
}

func TestRunScheduledTaskUsesTheCLIProcessAndSharedDatabase(t *testing.T) {
	root := t.TempDir()
	testPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	databaseDir := filepath.Join(root, "database")
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DATABASE_DIR", databaseDir)
	cfg := config.DefaultConfig()
	cfg.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.I2P.Enabled = false
	cfg.Server.Port = testPort
	cfg.Server.Notifications.Email.SMTP.Host = ""
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("0", 64)
	for name, task := range cfg.Server.Scheduler.Tasks {
		task.Enabled = name == "database_check"
		cfg.Server.Scheduler.Tasks[name] = task
	}
	zipcodeData, err := data.ReadFile("zipcodes.json")
	if err != nil {
		t.Fatal(err)
	}
	listenCalls := 0
	err = run(context.Background(), RunConfig{
		ApplicationConfig: cfg,
		ConfigPath:        filepath.Join(root, "config", "server.yml"),
		ConfigDir:         filepath.Join(root, "config"),
		DataDir:           filepath.Join(root, "data"),
		LogsDir:           filepath.Join(root, "logs"),
		CacheDir:          filepath.Join(root, "cache"),
		BackupDir:         filepath.Join(root, "backups"),
		PIDFile:           filepath.Join(root, "server.pid"),
		AddressOverride:   "127.0.0.1",
		PortOverride:      testPort,
		Version:           "test",
		CommitID:          "test",
		BuildDate:         "2026-01-01T00:00:00Z",
		SchedulerTask:     "database_check",
		ZipcodeData:       zipcodeData,
		Listen: func(string, string) (net.Listener, error) {
			listenCalls++
			return nil, errors.New("scheduled task runtime must not bind the web listener")
		},
	})
	if err != nil {
		t.Fatalf("run scheduled database task: %v", err)
	}
	if listenCalls != 0 {
		t.Fatalf("scheduled task runtime attempted %d web listener binds", listenCalls)
	}
	if _, err := os.Stat(filepath.Join(root, "server.pid")); !os.IsNotExist(err) {
		t.Fatalf("scheduled task runtime created a server PID file: %v", err)
	}
	db, err := database.Initialize(filepath.Join(databaseDir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	state, exists, err := db.GetScheduledTask("database_check")
	if err != nil || !exists || state.LastStatus != "success" || state.RunCount != 1 {
		t.Fatalf("manual task state = %+v, exists=%t, err=%v", state, exists, err)
	}
	audit, err := os.ReadFile(filepath.Join(root, "logs", "audit.log"))
	if err != nil {
		t.Fatalf("read manual task audit log: %v", err)
	}
	if strings.Count(string(audit), `"event":"scheduler.task_run"`) != 1 || strings.Contains(string(audit), `"event":"scheduler.task_manual_run"`) || strings.Contains(string(audit), `"event":"scheduler.task_succeeded"`) {
		t.Fatalf("manual task audit log has unexpected task events: %s", audit)
	}
}

func TestRunValidatesItsConfiguration(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	ctx := context.Background()
	for _, cfg := range []ListenerConfig{{}, {Listener: listener}, {Server: &http.Server{}, Listener: listener}, {Server: &http.Server{}, Listener: listener, Ready: make(chan net.Addr)}} {
		if err := serve(ctx, cfg); err == nil {
			t.Errorf("Run(%#v) succeeded without its required configuration", cfg)
		}
	}
	var nilContext context.Context
	if err := serve(nilContext, ListenerConfig{Server: &http.Server{Handler: http.NotFoundHandler()}, Listener: listener}); err == nil {
		t.Error("Run accepted a nil context")
	}
}

func TestRunReturnsWhenListenerIsAlreadyClosed(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	err = serve(context.Background(), ListenerConfig{
		Server:   &http.Server{Handler: http.NotFoundHandler()},
		Listener: listener,
	})
	if err != nil {
		t.Fatalf("Run with a closed listener returned %v, want nil", err)
	}
}

func TestRunWithoutReadyChannelShutsDownOnCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- serve(ctx, ListenerConfig{Server: &http.Server{Handler: http.NotFoundHandler()}, Listener: listener})
	}()
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Run shutdown returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
}

func TestRunHonorsCancellationWhileReportingReadiness(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan net.Addr)
	result := make(chan error, 1)
	go func() {
		result <- serve(ctx, ListenerConfig{
			Server:   &http.Server{Handler: http.NotFoundHandler()},
			Listener: listener,
			Ready:    ready,
		})
	}()
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Run shutdown before readiness returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not honor cancellation while reporting readiness")
	}
}
