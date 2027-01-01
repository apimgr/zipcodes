package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrI2PDisabled                      = errors.New("i2p disabled")
	ErrNoProvider                       = errors.New("no I2P provider available")
	ErrI2PReseedCertificatesUnavailable = errors.New("I2P reseed certificate directory unavailable")
	ErrDuplicatedDestination            = errors.New("I2P destination already has an active session")
	ErrI2PStartupRetriesExhausted       = errors.New("I2P SAM readiness retries exhausted")
)

var i2pSAMReadinessRetryDelays = [...]time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second}

func i2pSAMReadinessRetryDelay(attempt int) (time.Duration, bool) {
	if attempt < 0 || attempt >= len(i2pSAMReadinessRetryDelays) {
		return 0, false
	}
	return i2pSAMReadinessRetryDelays[attempt], true
}

type Provider string

const (
	ProviderNone Provider = "none"
	ProviderI2PD Provider = "i2pd"
	ProviderSAM  Provider = "sam"
)

type I2PConfig struct {
	Enabled          bool   `yaml:"enabled" json:"enabled"`
	Binary           string `yaml:"binary" json:"binary"`
	SAMAddress       string `yaml:"sam_address" json:"sam_address"`
	VirtualPort      int    `yaml:"virtual_port" json:"virtual_port"`
	InboundLength    int    `yaml:"inbound_length" json:"inbound_length"`
	OutboundLength   int    `yaml:"outbound_length" json:"outbound_length"`
	InboundQuantity  int    `yaml:"inbound_quantity" json:"inbound_quantity"`
	OutboundQuantity int    `yaml:"outbound_quantity" json:"outbound_quantity"`
	SignatureType    int    `yaml:"signature_type" json:"signature_type"`
	BootstrapTimeout int    `yaml:"bootstrap_timeout" json:"bootstrap_timeout"`
}

type Paths struct {
	Config string
	Data   string
	Logs   string
}

type I2PService struct {
	mu             sync.RWMutex
	ctx            context.Context
	cancel         context.CancelFunc
	cfg            I2PConfig
	paths          Paths
	provider       Provider
	address        string
	listener       net.Listener
	backendPort    int
	samAddress     string
	samConn        net.Conn
	forwardConn    net.Conn
	i2pd           *exec.Cmd
	i2pdExited     chan struct{}
	i2pdBinary     string
	sessionID      string
	status         string
	forwardMu      sync.Mutex
	forwardStarted bool
	lost           chan struct{}
	closeOnce      sync.Once
	monitorStarted bool
}

// StartI2P reserves the private backend listener before establishing the SAM session.
// The caller must serve BackendListener before calling StartForward.
func StartI2P(ctx context.Context, cfg I2PConfig, dirs Paths) (*I2PService, error) {
	if !cfg.Enabled {
		return nil, ErrI2PDisabled
	}
	cfg = normalizedConfig(cfg)
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	provider, binary := resolveProvider(cfg)
	if provider == ProviderNone {
		if cfg.SAMAddress == "" {
			return nil, fmt.Errorf("%w: i2pd was not found and no external SAM address is configured", ErrNoProvider)
		}
		return nil, fmt.Errorf("%w at %s", ErrNoProvider, cfg.SAMAddress)
	}
	if err := ensureI2PDirs(dirs); err != nil {
		return nil, err
	}
	listener, port, err := allocateBackendListener()
	if err != nil {
		return nil, err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	s := &I2PService{
		ctx: serviceCtx, cancel: cancel, cfg: cfg, paths: dirs, provider: provider,
		listener: listener, backendPort: port, status: "starting", lost: make(chan struct{}, 1), i2pdBinary: binary,
	}
	if provider == ProviderI2PD {
		s.samAddress, err = s.startI2PD(binary)
	} else {
		s.samAddress = cfg.SAMAddress
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.createSession(); err != nil {
		_ = s.Close()
		return nil, err
	}
	s.mu.Lock()
	s.status = "building"
	s.mu.Unlock()
	return s, nil
}

func normalizedConfig(cfg I2PConfig) I2PConfig {
	defaults := DefaultConfig()
	if cfg.VirtualPort == 0 {
		cfg.VirtualPort = defaults.VirtualPort
	}
	if cfg.InboundLength == 0 {
		cfg.InboundLength = defaults.InboundLength
	}
	if cfg.OutboundLength == 0 {
		cfg.OutboundLength = defaults.OutboundLength
	}
	if cfg.InboundQuantity == 0 {
		cfg.InboundQuantity = defaults.InboundQuantity
	}
	if cfg.OutboundQuantity == 0 {
		cfg.OutboundQuantity = defaults.OutboundQuantity
	}
	if cfg.SignatureType == 0 {
		cfg.SignatureType = defaults.SignatureType
	}
	if cfg.BootstrapTimeout == 0 {
		cfg.BootstrapTimeout = defaults.BootstrapTimeout
	}
	return cfg
}

func DefaultConfig() I2PConfig {
	return I2PConfig{VirtualPort: 80, InboundLength: 3, OutboundLength: 3, InboundQuantity: 5, OutboundQuantity: 5, SignatureType: 7, BootstrapTimeout: 300}
}

func validateConfig(cfg I2PConfig) error {
	if cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		return errors.New("i2p virtual_port must be between 1 and 65535")
	}
	if cfg.InboundLength < 0 || cfg.InboundLength > 7 || cfg.OutboundLength < 0 || cfg.OutboundLength > 7 {
		return errors.New("i2p tunnel lengths must be between 0 and 7")
	}
	if cfg.InboundQuantity < 1 || cfg.InboundQuantity > 16 || cfg.OutboundQuantity < 1 || cfg.OutboundQuantity > 16 {
		return errors.New("i2p tunnel quantities must be between 1 and 16")
	}
	if cfg.BootstrapTimeout < 30 || cfg.BootstrapTimeout > 600 {
		return errors.New("i2p bootstrap_timeout must be between 30 and 600 seconds")
	}
	return nil
}

func resolveProvider(cfg I2PConfig) (Provider, string) {
	if binary, err := resolveI2PDBinary(cfg); err == nil {
		return ProviderI2PD, binary
	}
	if cfg.SAMAddress == "" {
		return ProviderNone, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := samDial(ctx, cfg.SAMAddress)
	if err != nil {
		return ProviderNone, ""
	}
	_ = conn.Close()
	return ProviderSAM, ""
}

func resolveI2PDBinary(cfg I2PConfig) (string, error) {
	if cfg.Binary != "" {
		info, err := os.Stat(cfg.Binary)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("configured i2pd binary is a directory")
		}
		return cfg.Binary, nil
	}
	for _, path := range []string{"/usr/bin/i2pd", "/usr/sbin/i2pd", "/usr/local/bin/i2pd", "/opt/homebrew/bin/i2pd"} {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return exec.LookPath("i2pd")
}

func ensureI2PDirs(dirs Paths) error {
	if dirs.Config == "" || dirs.Data == "" || dirs.Logs == "" {
		return errors.New("i2p config, data, and log directories are required")
	}
	for _, path := range []string{filepath.Join(dirs.Config, "i2p"), filepath.Join(dirs.Data, "i2p"), filepath.Join(dirs.Data, "i2p", "site")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create i2p directory %s: %w", path, err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("secure i2p directory %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(dirs.Logs, 0o750); err != nil {
		return fmt.Errorf("create i2p log directory: %w", err)
	}
	return nil
}

func allocateBackendListener() (net.Listener, int, error) {
	start := rand.IntN(1000)
	for i := 0; i < 1000; i++ {
		port := 64000 + (start+i)%1000
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return listener, port, nil
		}
	}
	return nil, 0, errors.New("no available I2P backend port in 64000-64999")
}

func (s *I2PService) BackendListener() net.Listener {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listener
}
func (s *I2PService) BackendPort() int   { return s.backendPort }
func (s *I2PService) Address() string    { s.mu.RLock(); defer s.mu.RUnlock(); return s.address }
func (s *I2PService) Provider() Provider { return s.provider }
func (s *I2PService) Status() string     { s.mu.RLock(); defer s.mu.RUnlock(); return s.status }

func (s *I2PService) RegenerateAddress() (string, error) {
	s.forwardMu.Lock()
	s.mu.Lock()
	if s.forwardConn != nil {
		_ = s.forwardConn.Close()
		s.forwardConn = nil
	}
	if s.samConn != nil {
		_ = s.samConn.Close()
		s.samConn = nil
	}
	s.forwardStarted = false
	s.status = "starting"
	s.address = ""
	s.mu.Unlock()
	for {
		select {
		case <-s.lost:
		default:
			goto drained
		}
	}
drained:
	siteDir := filepath.Join(s.paths.Data, "i2p", "site")
	if err := os.RemoveAll(siteDir); err != nil {
		s.forwardMu.Unlock()
		return "", err
	}
	if err := os.MkdirAll(siteDir, 0o700); err != nil {
		s.forwardMu.Unlock()
		return "", err
	}
	if err := os.Chmod(siteDir, 0o700); err != nil {
		s.forwardMu.Unlock()
		return "", err
	}
	s.forwardMu.Unlock()
	if err := s.createSession(); err != nil {
		return "", err
	}
	if err := s.StartForward(); err != nil {
		return "", err
	}
	return s.Address(), nil
}

func (s *I2PService) StartForward() error {
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if s.forwardStarted {
		return nil
	}
	s.mu.RLock()
	listenerReady := s.listener != nil
	id := s.sessionID
	samAddress := s.samAddress
	s.mu.RUnlock()
	if !listenerReady {
		return errors.New("i2p backend listener is unavailable")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	conn, reader, err := samDial(ctx, samAddress)
	if err != nil {
		return err
	}
	rep, err := samCommand(conn, reader, 10*time.Second, "STREAM FORWARD ID=%s PORT=%d HOST=127.0.0.1 SILENT=true", id, s.backendPort)
	if err != nil || rep.kv["RESULT"] != "OK" {
		_ = conn.Close()
		return errors.New("STREAM FORWARD failed")
	}
	s.mu.Lock()
	s.forwardConn = conn
	s.status = "running"
	s.mu.Unlock()
	s.forwardStarted = true
	s.watchConnection(conn)
	s.startMonitor()
	return nil
}

func (s *I2PService) newSessionID() string { return fmt.Sprintf("site-%d", os.Getpid()) }

func (s *I2PService) createSession() error {
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(s.cfg.BootstrapTimeout+10)*time.Second)
	defer cancel()
	s.mu.RLock()
	samAddress := s.samAddress
	s.mu.RUnlock()
	conn, reader, err := samDial(ctx, samAddress)
	if err != nil {
		return fmt.Errorf("connect to I2P SAM: %w", err)
	}
	priv, err := s.loadOrCreateDestination(conn, reader)
	if err != nil {
		_ = conn.Close()
		return err
	}
	dest, err := destinationBytes(priv)
	if err != nil {
		_ = conn.Close()
		return err
	}
	address := b32Address(dest)
	if err := writeI2PHostname(filepath.Join(s.paths.Data, "i2p", "site", "hostname"), address); err != nil {
		_ = conn.Close()
		return fmt.Errorf("persist I2P hostname: %w", err)
	}
	id := s.newSessionID()
	for attempt := 0; attempt < 2; attempt++ {
		rep, cmdErr := samCommand(conn, reader, time.Duration(s.cfg.BootstrapTimeout)*time.Second,
			"SESSION CREATE STYLE=STREAM ID=%s DESTINATION=%s i2cp.leaseSetEncType=4 inbound.length=%d outbound.length=%d inbound.quantity=%d outbound.quantity=%d",
			id, priv, s.cfg.InboundLength, s.cfg.OutboundLength, s.cfg.InboundQuantity, s.cfg.OutboundQuantity)
		if cmdErr != nil {
			_ = conn.Close()
			return fmt.Errorf("SESSION CREATE: %w", cmdErr)
		}
		if rep.kv["RESULT"] == "OK" {
			s.mu.Lock()
			s.samConn = conn
			s.address = address
			s.status = "building"
			s.sessionID = id
			s.mu.Unlock()
			s.watchConnection(conn)
			return nil
		}
		if rep.kv["RESULT"] == "DUPLICATED_ID" && attempt == 0 {
			id = fmt.Sprintf("site-%d-retry", os.Getpid())
			continue
		}
		if rep.kv["RESULT"] == "DUPLICATED_DEST" {
			_ = conn.Close()
			return ErrDuplicatedDestination
		}
		_ = conn.Close()
		return fmt.Errorf("SESSION CREATE failed: %s", rep.kv["RESULT"])
	}
	_ = conn.Close()
	return errors.New("SESSION CREATE failed")
}

// writeI2PHostname atomically persists only the public address. Destination
// credentials remain confined to site-keys.dat.
func writeI2PHostname(path, address string) error {
	if !strings.HasSuffix(address, ".b32.i2p") || strings.ContainsAny(address, "\r\n") {
		return errors.New("invalid I2P hostname")
	}
	if current, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(current)) == address {
		return os.Chmod(path, 0o644)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hostname-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(address + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func (s *I2PService) loadOrCreateDestination(conn net.Conn, reader *bufioReader) (string, error) {
	path := filepath.Join(s.paths.Data, "i2p", "site", "site-keys.dat")
	data, err := os.ReadFile(path)
	if err == nil {
		priv := strings.TrimSpace(string(data))
		if _, err := destinationBytes(priv); err != nil {
			return "", fmt.Errorf("corrupt destination key file %s: %w", path, err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return "", fmt.Errorf("secure destination key file %s: %w", path, err)
		}
		return priv, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	rep, err := samCommand(conn, reader, 10*time.Second, "DEST GENERATE SIGNATURE_TYPE=%d", s.cfg.SignatureType)
	if err != nil {
		return "", err
	}
	priv := rep.kv["PRIV"]
	if _, err := destinationBytes(priv); err != nil {
		return "", errors.New("DEST GENERATE returned an unusable destination key")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".site-keys-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := tmp.WriteString(priv); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return priv, nil
}

func b32Address(destination []byte) string {
	hash := sha256.Sum256(destination)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(hash[:])) + ".b32.i2p"
}

func (s *I2PService) Close() error {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Lock()
		if s.forwardConn != nil {
			_ = s.forwardConn.Close()
			s.forwardConn = nil
		}
		if s.samConn != nil {
			_ = s.samConn.Close()
			s.samConn = nil
		}
		if s.listener != nil {
			_ = s.listener.Close()
			s.listener = nil
		}
		s.status = "disabled"
		s.mu.Unlock()
		if s.i2pd != nil {
			stopI2PD(s.i2pd, s.i2pdExited)
		}
	})
	return nil
}

func (s *I2PService) startMonitor() {
	s.mu.Lock()
	if s.monitorStarted {
		s.mu.Unlock()
		return
	}
	s.monitorStarted = true
	s.mu.Unlock()
	go s.monitor()
}

func (s *I2PService) monitor() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.lost:
			s.setStatus("error")
			s.reconnect()
		case <-ticker.C:
			if s.provider == ProviderSAM {
				ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
				s.mu.RLock()
				samAddress := s.samAddress
				s.mu.RUnlock()
				conn, _, err := samDial(ctx, samAddress)
				if err == nil {
					_, err = fmt.Fprintln(conn, "QUIT")
					_ = conn.Close()
				}
				cancel()
				if err != nil {
					failures++
				} else {
					failures = 0
				}
				if failures >= 3 {
					failures = 0
					s.setStatus("error")
					s.reconnect()
				}
			} else if s.i2pdExited != nil {
				select {
				case <-s.i2pdExited:
					s.setStatus("error")
					s.reconnect()
				default:
				}
			}
		}
	}
}

func (s *I2PService) watchConnection(conn net.Conn) {
	go func() {
		var data [1]byte
		if _, err := conn.Read(data[:]); err != nil && s.ctx.Err() == nil {
			s.mu.RLock()
			current := s.samConn == conn || s.forwardConn == conn
			s.mu.RUnlock()
			if !current {
				return
			}
			select {
			case s.lost <- struct{}{}:
			default:
			}
		}
	}()
}

func (s *I2PService) reconnect() {
	backoff := 5 * time.Second
	for s.ctx.Err() == nil {
		select {
		case <-s.lost:
		default:
		}
		s.forwardMu.Lock()
		s.mu.Lock()
		if s.forwardConn != nil {
			_ = s.forwardConn.Close()
			s.forwardConn = nil
		}
		if s.samConn != nil {
			_ = s.samConn.Close()
			s.samConn = nil
		}
		s.forwardStarted = false
		s.status = "starting"
		s.mu.Unlock()
		s.forwardMu.Unlock()
		canStart := true
		if s.provider == ProviderI2PD && s.i2pdExited != nil {
			select {
			case <-s.i2pdExited:
				stopI2PD(s.i2pd, s.i2pdExited)
				s.i2pd = nil
				address, err := s.startI2PD(s.i2pdBinary)
				if err != nil {
					s.setStatus("error")
					canStart = false
				} else {
					s.mu.Lock()
					s.samAddress = address
					s.mu.Unlock()
				}
			default:
			}
		}
		if canStart {
			if err := s.createSession(); err == nil {
				if err = s.StartForward(); err == nil {
					return
				}
			} else if errors.Is(err, ErrDuplicatedDestination) {
				backoff = 60 * time.Second
			}
		}
		s.setStatus("error")
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 300*time.Second {
			backoff = 300 * time.Second
		}
	}
}

func (s *I2PService) setStatus(status string) { s.mu.Lock(); s.status = status; s.mu.Unlock() }
