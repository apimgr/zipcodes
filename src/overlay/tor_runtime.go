package overlay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cretz/bine/control"
	"github.com/pires/go-proxyproto"
	"golang.org/x/net/proxy"
)

var (
	controlPortPattern   = regexp.MustCompile(`^PORT=(127\.0\.0\.1:[0-9]{1,5})\n$`)
	onionHostnamePattern = regexp.MustCompile(`^[a-z2-7]{56}\.onion$`)
)

var ErrTorUnavailable = errors.New("tor binary unavailable")

// TorService owns one app-scoped Tor process and its hidden-service backend.
type TorService struct {
	ctx             context.Context
	cancel          context.CancelFunc
	cmd             *exec.Cmd
	ctrl            *control.Conn
	ctrlSocket      net.Conn
	eventSocket     net.Conn
	backend         net.Listener
	proxyBackend    net.Listener
	backendPort     int
	pidPath         string
	onionAddress    string
	dialer          proxy.ContextDialer
	closeOnce       sync.Once
	processExited   chan struct{}
	processErr      error
	processErrLock  sync.Mutex
	controlPortFile string
}

// TorRuntimeStatus is the public-safe control status for the managed Tor process.
type TorRuntimeStatus struct {
	Running            bool   `json:"running"`
	PID                int    `json:"pid,omitempty"`
	Version            string `json:"version"`
	OnionAddress       string `json:"onion_address,omitempty"`
	BootstrapPercent   int    `json:"bootstrap_percent"`
	CircuitEstablished bool   `json:"circuit_established"`
}

// StartTor starts the dedicated Tor process and waits for bootstrap and a valid onion hostname.
func StartTor(ctx context.Context, cfg TorConfig, dirs Paths) (*TorService, error) {
	if dirs.Logs == "" {
		return nil, errors.New("tor log directory is required")
	}
	if cfg.StartupTimeout < 10 || cfg.StartupTimeout > 300 || cfg.BootstrapTimeout < 30 || cfg.BootstrapTimeout > 600 {
		return nil, errors.New("tor startup or bootstrap timeout is outside its supported range")
	}
	binary, err := resolveTorBinary(cfg.Binary)
	if err != nil {
		return nil, err
	}
	if err := EnsureTorFiles(dirs); err != nil {
		return nil, err
	}
	backend, port, err := allocateTorBackendListener()
	if err != nil {
		return nil, err
	}
	proxyBackend := &proxyproto.Listener{Listener: backend, ReadHeaderTimeout: 10 * time.Second}
	torDir := filepath.Join(dirs.Data, "tor")
	hsDir := filepath.Join(torDir, "site")
	torrc, err := RenderTorConfig(cfg, TorFiles{
		DataDir: torDir, HiddenService: hsDir, ControlPortFile: filepath.Join(torDir, "control_port"),
		PID: os.Getpid(), BackendPort: port,
	})
	if err != nil {
		_ = backend.Close()
		return nil, err
	}
	torrcPath := filepath.Join(dirs.Config, "tor", "torrc")
	if err := WriteTorConfig(torrcPath, torrc); err != nil {
		_ = backend.Close()
		return nil, err
	}
	service, err := spawnTor(ctx, binary, torrcPath, torDir, filepath.Join(dirs.Logs, "tor.log"), cfg.StartupTimeout)
	if err != nil {
		_ = backend.Close()
		return nil, err
	}
	service.backend, service.proxyBackend, service.backendPort = backend, proxyBackend, port
	service.ctx, service.cancel = context.WithCancel(ctx)
	ctrlCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.BootstrapTimeout)*time.Second)
	defer cancel()
	if err := service.connectControl(ctrlCtx, filepath.Join(torDir, "control_port")); err != nil {
		_ = service.Close()
		return nil, err
	}
	if err := service.bootstrap(ctrlCtx); err != nil {
		_ = service.Close()
		return nil, err
	}
	service.onionAddress, err = waitOnionHostname(ctrlCtx, filepath.Join(hsDir, "hostname"))
	if err != nil {
		_ = service.Close()
		return nil, err
	}
	if cfg.UseNetwork {
		service.dialer, err = torSOCKSDialer(service.ctrl)
		if err != nil {
			_ = service.Close()
			return nil, err
		}
	}
	return service, nil
}

func resolveTorBinary(override string) (string, error) {
	if override != "" {
		info, err := os.Stat(override)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("configured Tor binary is not an executable file: %s", override)
		}
		return override, nil
	}
	for _, path := range []string{"/usr/bin/tor", "/usr/sbin/tor", "/usr/local/bin/tor", "/opt/homebrew/bin/tor"} {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	if path, err := exec.LookPath("tor"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("%w: hidden service disabled", ErrTorUnavailable)
}

// ResolveTorBinary reports the dedicated Tor executable selected for a server instance.
func ResolveTorBinary(override string) (string, error) {
	return resolveTorBinary(override)
}

func allocateTorBackendListener() (net.Listener, int, error) {
	for port := 64000; port <= 64999; port++ {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			return listener, port, nil
		}
	}
	return nil, 0, errors.New("no available Tor backend port in 64000-64999")
}

func spawnTor(ctx context.Context, binary, torrcPath, dataDir, logPath string, startupTimeout int) (*TorService, error) {
	controlFile := filepath.Join(dataDir, "control_port")
	if err := os.Remove(controlFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale Tor control port file: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		return nil, fmt.Errorf("create Tor log directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open Tor log file: %w", err)
	}
	if err := enforceTorPrivate(logPath, 0o600); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("secure Tor log file: %w", err)
	}
	cmd := exec.Command(binary, "-f", torrcPath)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	setParentDeathSignal(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start dedicated Tor process: %w", err)
	}
	exited := make(chan struct{})
	pidPath := filepath.Join(dataDir, "tor.pid")
	service := &TorService{cmd: cmd, processExited: exited, pidPath: pidPath}
	go func() {
		service.setProcessError(cmd.Wait())
		_ = logFile.Close()
		close(exited)
	}()
	if err := writePrivateTorFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n")); err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("write Tor pid file: %w", err)
	}
	if _, err := waitControlPort(ctx, service, controlFile, time.Duration(startupTimeout)*time.Second); err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("tor control port startup: %w", err)
	}
	return service, nil
}

func waitControlPort(ctx context.Context, service *TorService, file string, timeout time.Duration) (string, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-service.processExited:
			return "", fmt.Errorf("tor exited before opening control port: %v", service.getProcessError())
		default:
		}
		if data, err := os.ReadFile(file); err == nil {
			if match := controlPortPattern.FindSubmatch(data); match != nil {
				address := string(match[1])
				_, rawPort, err := net.SplitHostPort(address)
				port, parseErr := strconv.Atoi(rawPort)
				if err == nil && parseErr == nil && port >= 1 && port <= 65535 {
					return address, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("control_port file not ready after %s", timeout)
		case <-service.processExited:
			return "", fmt.Errorf("tor exited before opening control port: %v", service.getProcessError())
		case <-ticker.C:
		}
	}
}

func (s *TorService) connectControl(ctx context.Context, controlFile string) error {
	address, err := waitControlPort(ctx, s, controlFile, time.Until(deadlineFromContext(ctx)))
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("connect Tor control port: %w", err)
	}
	ctrl := control.NewConn(textproto.NewConn(conn))
	if err := ctrl.Authenticate(""); err != nil {
		_ = ctrl.Close()
		return fmt.Errorf("authenticate Tor control connection: %w", err)
	}
	s.ctrl = ctrl
	s.ctrlSocket = conn
	s.controlPortFile = controlFile
	return nil
}

// CheckControl verifies the managed Tor control endpoint is responsive using an isolated connection.
func (s *TorService) CheckControl(ctx context.Context) error {
	if s.controlPortFile == "" {
		return errors.New("tor control port file is unavailable")
	}
	address, err := waitControlPort(ctx, s, s.controlPortFile, time.Until(deadlineFromContext(ctx)))
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("connect to Tor control endpoint: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set Tor control health deadline: %w", err)
	}
	controlConn := control.NewConn(textproto.NewConn(conn))
	defer func() { _ = controlConn.Close() }()
	if err := controlConn.Authenticate(""); err != nil {
		return fmt.Errorf("authenticate Tor control health check: %w", err)
	}
	if _, err := controlConn.GetInfo("status/bootstrap-phase"); err != nil {
		return fmt.Errorf("query Tor bootstrap health: %w", err)
	}
	return nil
}

// RuntimeStatus reads process and bootstrap state from an authenticated,
// short-lived control connection so it never races the background event reader.
func (s *TorService) RuntimeStatus(ctx context.Context) (TorRuntimeStatus, error) {
	status := TorRuntimeStatus{OnionAddress: s.onionAddress}
	if s.cmd != nil && s.cmd.Process != nil {
		select {
		case <-s.processExited:
			return status, nil
		default:
			status.PID = s.cmd.Process.Pid
		}
	}
	if s.controlPortFile == "" {
		return status, nil
	}
	address, err := waitControlPort(ctx, s, s.controlPortFile, time.Until(deadlineFromContext(ctx)))
	if err != nil {
		return status, err
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return status, fmt.Errorf("connect Tor control status: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return status, fmt.Errorf("set Tor status deadline: %w", err)
	}
	controlConn := control.NewConn(textproto.NewConn(conn))
	defer func() { _ = controlConn.Close() }()
	if err := controlConn.Authenticate(""); err != nil {
		return status, fmt.Errorf("authenticate Tor status connection: %w", err)
	}
	pairs, err := controlConn.GetInfo("version", "status/bootstrap-phase", "status/circuit-established")
	if err != nil {
		return status, fmt.Errorf("query Tor runtime status: %w", err)
	}
	status.Running = true
	for _, pair := range pairs {
		switch pair.Key {
		case "version":
			status.Version = strings.TrimSpace(pair.Val)
		case "status/bootstrap-phase":
			status.BootstrapPercent = parseTorBootstrapPercent(pair.Val)
		case "status/circuit-established":
			status.CircuitEstablished = strings.TrimSpace(pair.Val) == "1"
		}
	}
	return status, nil
}

func parseTorBootstrapPercent(value string) int {
	for _, field := range strings.Fields(value) {
		if strings.HasPrefix(field, "PROGRESS=") {
			percent, err := strconv.Atoi(strings.TrimPrefix(field, "PROGRESS="))
			if err == nil {
				if percent < 0 {
					return 0
				}
				if percent > 100 {
					return 100
				}
				return percent
			}
		}
	}
	return 0
}

func deadlineFromContext(ctx context.Context) time.Time {
	if deadline, ok := ctx.Deadline(); ok {
		return deadline
	}
	return time.Now().Add(600 * time.Second)
}

func (s *TorService) bootstrap(ctx context.Context) error {
	events := make(chan control.Event, 32)
	address, err := waitControlPort(ctx, s, s.controlPortFile, time.Until(deadlineFromContext(ctx)))
	if err != nil {
		return err
	}
	eventSocket, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("connect Tor event control port: %w", err)
	}
	eventControl := control.NewConn(textproto.NewConn(eventSocket))
	if err := eventSocket.SetDeadline(deadlineFromContext(ctx)); err != nil {
		_ = eventSocket.Close()
		return fmt.Errorf("set Tor event control deadline: %w", err)
	}
	if err := eventControl.Authenticate(""); err != nil {
		_ = eventSocket.Close()
		return fmt.Errorf("authenticate Tor event control connection: %w", err)
	}
	if err := eventSocket.SetDeadline(time.Time{}); err != nil {
		_ = eventSocket.Close()
		return fmt.Errorf("clear Tor event control deadline: %w", err)
	}
	s.eventSocket = eventSocket
	if err := eventControl.AddEventListener(events, control.EventCodeStatusClient, control.EventCodeHSDesc); err != nil {
		return fmt.Errorf("subscribe to Tor bootstrap events: %w", err)
	}
	if pairs, err := s.ctrl.GetInfo("status/bootstrap-phase"); err == nil {
		for _, pair := range pairs {
			if pair.Key == "status/bootstrap-phase" && bootstrapComplete(pair.Val) {
				return nil
			}
		}
	}
	go func() { _ = eventControl.HandleEvents(s.ctx) }()
	if err := s.ctrl.SetConf(&control.KeyVal{Key: "DisableNetwork", Val: "0"}); err != nil {
		return fmt.Errorf("enable Tor network: %w", err)
	}
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("tor bootstrap: %w", ctx.Err())
		case event := <-events:
			status, ok := event.(*control.StatusEvent)
			if ok && status.Type == control.EventCodeStatusClient && status.Action == "BOOTSTRAP" && status.Arguments["PROGRESS"] == "100" {
				return nil
			}
		case <-s.processExited:
			return fmt.Errorf("tor exited during bootstrap: %v", s.getProcessError())
		}
	}
}

func bootstrapComplete(value string) bool {
	for _, field := range strings.Fields(value) {
		if field == "PROGRESS=100" {
			return true
		}
	}
	return false
}

func waitOnionHostname(ctx context.Context, path string) (string, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(path); err == nil {
			address := strings.TrimSpace(string(data))
			if onionHostnamePattern.MatchString(address) {
				return address, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("tor hostname was not published: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func torSOCKSDialer(ctrl *control.Conn) (proxy.ContextDialer, error) {
	pairs, err := ctrl.GetInfo("net/listeners/socks")
	if err != nil {
		return nil, fmt.Errorf("get Tor SOCKS listener: %w", err)
	}
	for _, pair := range pairs {
		if pair.Key != "net/listeners/socks" {
			continue
		}
		address := strings.Trim(strings.TrimSpace(pair.Val), `"[]`)
		host, port, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return nil, errors.New("tor SOCKS listener is not bound to loopback")
		}
		proxyDialer, err := proxy.SOCKS5("tcp", net.JoinHostPort(host, port), nil, proxy.Direct)
		if err != nil {
			return nil, err
		}
		contextDialer, ok := proxyDialer.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("tor SOCKS dialer does not support contexts")
		}
		return contextDialer, nil
	}
	return nil, errors.New("tor SOCKS listener was not reported")
}

// BackendListener returns the dedicated PROXY-protocol listener for the hidden service.
func (s *TorService) BackendListener() net.Listener { return s.proxyBackend }

// BackendPort returns the app-private port Tor forwards hidden-service traffic to.
func (s *TorService) BackendPort() int { return s.backendPort }

// Done closes when the managed Tor process exits.
func (s *TorService) Done() <-chan struct{} { return s.processExited }

// OnionAddress returns the published v3 onion hostname.
func (s *TorService) OnionAddress() string { return s.onionAddress }

// OutboundEnabled reports whether Tor SOCKS routing is ready.
func (s *TorService) OutboundEnabled() bool { return s.dialer != nil }

// GetHTTPClient returns a bounded HTTP client with optional Tor routing.
func (s *TorService) GetHTTPClient(useTor bool) *http.Client {
	if !useTor || s.dialer == nil {
		return &http.Client{Timeout: 30 * time.Second}
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DialContext: s.dialer.DialContext}}
}

// Close stops Tor and closes its hidden-service listener.
func (s *TorService) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.backend != nil {
			_ = s.backend.Close()
		}
		if s.eventSocket != nil {
			_ = s.eventSocket.Close()
			s.eventSocket = nil
		}
		if s.ctrl != nil {
			if s.ctrlSocket != nil {
				_ = s.ctrlSocket.SetDeadline(time.Now().Add(time.Second))
			}
			_ = s.ctrl.Signal("SHUTDOWN")
			_ = s.ctrl.Close()
			s.ctrlSocket = nil
		}
		if s.cmd != nil && s.cmd.Process != nil && s.processExited != nil && s.ctrl != nil {
			select {
			case <-s.processExited:
			case <-time.After(10 * time.Second):
				closeErr = stopTorProcess(s.cmd, s.processExited)
			}
		}
		if s.cmd != nil && s.cmd.Process != nil && s.processExited != nil && s.ctrl == nil {
			closeErr = stopTorProcess(s.cmd, s.processExited)
		}
		if s.cmd != nil && s.cmd.Process != nil && s.pidPath != "" {
			if data, err := os.ReadFile(s.pidPath); err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(s.cmd.Process.Pid) {
				if err := os.Remove(s.pidPath); err != nil && !errors.Is(err, os.ErrNotExist) && closeErr == nil {
					closeErr = err
				}
			}
		}
	})
	return closeErr
}

func (s *TorService) setProcessError(err error) {
	s.processErrLock.Lock()
	s.processErr = err
	s.processErrLock.Unlock()
}

func (s *TorService) getProcessError() error {
	s.processErrLock.Lock()
	defer s.processErrLock.Unlock()
	return s.processErr
}
