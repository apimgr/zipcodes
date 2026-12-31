package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

var (
	ErrContextRequired  = errors.New("run context is required")
	ErrShutdownRequired = errors.New("process shutdown callback is required")
	ErrRestartRequired  = errors.New("server restart requested")
)

type StartupError struct {
	Code int
	Err  error
}

func (failure StartupError) Error() string { return failure.Err.Error() }
func (failure StartupError) Unwrap() error { return failure.Err }

// RunConfig contains the configuration resolved by the command-line entry
// point and process metadata required to start the application runtime.
type RunConfig struct {
	ApplicationConfig *config.ServerConfig
	ConfigPath        string
	ConfigDir         string
	DataDir           string
	LogsDir           string
	CacheDir          string
	BackupDir         string
	BackupDirExplicit bool
	PIDFile           string
	AddressOverride   string
	PortOverride      string
	BaseURLOverride   string
	BaseURLProvided   bool
	Version           string
	CommitID          string
	BuildEpoch        string
	BuildDate         string
	OfficialSite      string
	Lang              string
	Elevated          bool
	Daemonize         bool
	ModeOverride      string
	Color             string
	DebugFlagProvided bool
	DebugFlagValue    bool
	SchedulerTask     string
	ZipcodeData       []byte
	Listen            func(network, address string) (net.Listener, error)
	InitializeGeoIP   func(string) error
	PreboundListeners []net.Listener
	// Handler, Listener, and Ready support isolated lifecycle tests.
	Handler  http.Handler
	Listener net.Listener
	Ready    chan<- net.Addr
}

// ListenerConfig describes one already-bound HTTP listener and its server.
type ListenerConfig struct {
	Server   *http.Server
	Listener net.Listener
	Ready    chan<- net.Addr
}

func run(ctx context.Context, cfg RunConfig) error {
	if ctx == nil {
		return ErrContextRequired
	}
	if cfg.Handler != nil || cfg.Listener != nil {
		if cfg.Handler == nil || cfg.Listener == nil {
			return errors.New("test handler and listener must be provided together")
		}
		return serve(ctx, ListenerConfig{Server: &http.Server{Handler: cfg.Handler}, Listener: cfg.Listener, Ready: cfg.Ready})
	}
	if cfg.ApplicationConfig == nil && strings.TrimSpace(cfg.ConfigDir) == "" && strings.TrimSpace(cfg.ConfigPath) == "" {
		return errors.New("application configuration is required")
	}
	return runRuntime(ctx, cfg)
}

// Run starts the process configured by config.Load and gracefully shuts it
// down when ctx ends.
func Run(ctx context.Context, cfg config.ServerConfig) error {
	options := cfg.Runtime
	SetProcessBuildMetadata(options.Version, options.CommitID, options.BuildEpoch, options.BuildDate, options.OfficialSite)
	if ctx == nil {
		return ErrContextRequired
	}
	if err := updatepkg.MarkWindowsServerProcess(); err != nil {
		return err
	}
	if handled, err := updatepkg.RunWindowsReplacementHelperWithAudit(func(action, previous, attempted, failureStage, reason string) error {
		if strings.TrimSpace(options.LogsDir) == "" {
			return errors.New("windows update audit log directory is unavailable")
		}
		runConfig := RunConfig{
			Version: options.Version, CommitID: options.CommitID, BuildEpoch: options.BuildEpoch,
			BuildDate: options.BuildDate, ModeOverride: options.Mode,
			DebugFlagProvided: options.DebugProvided, DebugFlagValue: options.Debug,
		}
		manager, err := configureLogging(options.LogsDir, &cfg, runConfig, options.ConfigDir)
		if err != nil {
			return err
		}
		details := map[string]any{
			"previous_version": previous, "attempted_version": attempted,
			"new_version":  attempted,
			"operation_id": windowsUpdateOperationID(action, attempted),
		}
		if failureStage != "" {
			details["failure_stage"] = failureStage
		}
		if reason != "" {
			details["reason"] = reason
		}
		success := action != "update.rollback_failed"
		_, auditErr := manager.WriteAuditRequiredWithID(logging.AuditEvent{
			Event: action, Category: "update", ActorType: "system", TargetType: "release",
			TargetID: attempted, Source: "update", Details: details, Success: success,
		})
		closeErr := manager.Close()
		return errors.Join(auditErr, closeErr)
	}); handled {
		return err
	}
	if handled, err := runAsWindowsService(ctx, cfg); handled {
		return err
	}
	return runDirect(ctx, cfg)
}

func windowsUpdateOperationID(action, version string) string {
	if action == "update.installed" {
		return "update-installed:" + version
	}
	return "windows-" + strings.ReplaceAll(action, ".", "-") + ":" + version
}

func runDirect(ctx context.Context, cfg config.ServerConfig) error {
	if code := runCommand(ctx, cfg); code != 0 {
		return CommandError{Code: code}
	}
	return nil
}

// RunWithConfig runs the lower-level runtime configuration used by commands
// that have already resolved their operation-specific options.
func RunWithConfig(ctx context.Context, cfg RunConfig) error {
	return run(ctx, cfg)
}

func applyBaseURLOverride(cfg *config.ServerConfig, value string, provided bool) error {
	if cfg == nil || !provided {
		return nil
	}
	baseURL, err := config.NormalizeBaseURL(value)
	if err != nil {
		return fmt.Errorf("invalid --baseurl: %w", err)
	}
	cfg.Server.BaseURL = baseURL
	return nil
}

func RunListener(ctx context.Context, cfg ListenerConfig) error {
	return serve(ctx, cfg)
}

// serve manages one already-bound HTTP listener until context cancellation.
func serve(ctx context.Context, cfg ListenerConfig) error {
	if ctx == nil {
		return ErrContextRequired
	}
	if cfg.Server == nil {
		return errors.New("HTTP server is required")
	}
	if cfg.Listener == nil {
		return errors.New("HTTP listener is required")
	}
	if cfg.Server.Handler == nil {
		return errors.New("HTTP handler is required")
	}
	serveResult := make(chan error, 1)
	go func() { serveResult <- cfg.Server.Serve(cfg.Listener) }()
	if cfg.Ready != nil {
		select {
		case cfg.Ready <- cfg.Listener.Addr():
		case err := <-serveResult:
			if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			return shutdown(cfg.Server)
		}
	}
	select {
	case err := <-serveResult:
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		if err := shutdown(cfg.Server); err != nil {
			return err
		}
		err := <-serveResult
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	}
}

func shutdown(server *http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}
