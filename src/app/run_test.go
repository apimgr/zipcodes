package app

import (
	"context"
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

func TestRunRuntimeInitializesAndShutsDownWithCanceledContext(t *testing.T) {
	root := t.TempDir()
	testPort, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DATABASE_DIR", filepath.Join(root, "database"))
	cfg := config.DefaultConfig()
	cfg.Server.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.Server.I2P.Enabled = false
	cfg.Server.PIDFile = false
	cfg.Server.Port = testPort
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
	backupPath := filepath.Join(root, "backups-not-a-directory")
	if err := os.WriteFile(backupPath, []byte("unavailable backup path"), 0o600); err != nil {
		t.Fatal(err)
	}
	logsPath := filepath.Join(root, "logs-not-a-directory")
	if err := os.WriteFile(logsPath, []byte("unavailable logs path"), 0o600); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(root, "cache-not-a-directory")
	if err := os.WriteFile(cachePath, []byte("unavailable cache path"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = run(ctx, RunConfig{
		ApplicationConfig: cfg,
		ConfigPath:        filepath.Join(root, "config", "server.yml"),
		ConfigDir:         filepath.Join(root, "config"),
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
	})
	if err != nil {
		t.Fatalf("Run() with a canceled runtime context returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "custom.pid")); !os.IsNotExist(err) {
		t.Fatalf("disabled PID file exists or could not be inspected: %v", err)
	}
	if info, err := os.Stat(backupPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("unwritable backup path prevented startup or was modified: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(logsPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("unwritable log path prevented startup or was modified: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(cachePath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("unwritable cache path prevented startup or was modified: info=%v err=%v", info, err)
	}
}

func TestRunRuntimeContinuesAfterOneUnprivilegedListenerBindFails(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SMTP_HOST", "")
	t.Setenv("DOMAIN", "zipcodes.example")
	t.Setenv("DATABASE_DIR", filepath.Join(root, "database"))
	cfg := config.DefaultConfig()
	cfg.Server.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.Server.I2P.Enabled = false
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
			cfg.Server.Tor.Binary = filepath.Join(root, "missing-tor")
			cfg.Server.I2P.Enabled = false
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
	cfg.Server.Tor.Binary = filepath.Join(root, "missing-tor")
	cfg.Server.I2P.Enabled = false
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
