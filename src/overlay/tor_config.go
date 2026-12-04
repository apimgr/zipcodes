package overlay

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// TorConfig contains the Tor directives owned by the server process.
type TorConfig struct {
	Binary                    string
	StartupTimeout            int
	BootstrapTimeout          int
	UseNetwork                bool
	MaxCircuits               int
	CircuitTimeout            int
	SafeLogging               bool
	MaxStreamsPerCircuit      int
	CloseCircuitOnStreamLimit bool
	BandwidthRate             string
	BandwidthBurst            string
	MaxMonthlyBandwidth       string
	NumIntroPoints            int
	VirtualPort               int
}

// TorFiles contains the app-scoped paths and backend port used to render torrc.
type TorFiles struct {
	DataDir         string
	HiddenService   string
	ControlPortFile string
	PID             int
	BackendPort     int
}

// RenderTorConfig generates the private, app-owned Tor configuration.
func RenderTorConfig(cfg TorConfig, files TorFiles) (string, error) {
	if err := validateTorConfig(cfg, files); err != nil {
		return "", err
	}
	socks := "SocksPort 0"
	if cfg.UseNetwork {
		socks = "SocksPort 127.0.0.1:auto\nSocksPolicy accept 127.0.0.1"
	}
	safeLogging := 0
	if cfg.SafeLogging {
		safeLogging = 1
	}
	closeOnLimit := 0
	if cfg.CloseCircuitOnStreamLimit {
		closeOnLimit = 1
	}
	accounting := ""
	if cfg.MaxMonthlyBandwidth != "" && cfg.MaxMonthlyBandwidth != "unlimited" {
		accounting = fmt.Sprintf("\nAccountingStart month 1 00:00\nAccountingMax %s", cfg.MaxMonthlyBandwidth)
	}
	return fmt.Sprintf(`# SOCKS access is loopback-only; Tor chooses the runtime port.
%s
DataDirectory %s
ControlPort 127.0.0.1:auto
ControlPortWriteToFile %s
CookieAuthentication 1
DisableNetwork 1
__OwningControllerProcess %d
SafeLogging %d
MaxCircuitDirtiness 600
MaxClientCircuitsPending %d
LearnCircuitBuildTimeout 0
CircuitBuildTimeout %d
BandwidthRate %s
BandwidthBurst %s%s
ExitRelay 0
ExitPolicy reject *:*
ORPort 0
DirPort 0
PublishServerDescriptor 0
VanguardsLiteEnabled 1
HiddenServiceSingleHopMode 0
FetchDirInfoEarly 1
FetchDirInfoExtraEarly 1
DisableDebuggerAttachment 1
HiddenServiceDir %s
HiddenServiceVersion 3
HiddenServiceNumIntroductionPoints %d
HiddenServiceMaxStreams %d
HiddenServiceMaxStreamsCloseCircuit %d
HiddenServicePort %d 127.0.0.1:%d
HiddenServiceExportCircuitID haproxy
`, socks, files.DataDir, files.ControlPortFile, files.PID, safeLogging, cfg.MaxCircuits, cfg.CircuitTimeout, cfg.BandwidthRate, cfg.BandwidthBurst, accounting, files.HiddenService, cfg.NumIntroPoints, cfg.MaxStreamsPerCircuit, closeOnLimit, cfg.VirtualPort, files.BackendPort), nil
}

func validateTorConfig(cfg TorConfig, files TorFiles) error {
	for name, value := range map[string]string{"data directory": files.DataDir, "hidden service directory": files.HiddenService, "control port file": files.ControlPortFile} {
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("invalid Tor %s", name)
		}
	}
	if files.PID < 1 || files.BackendPort < 64000 || files.BackendPort > 64999 {
		return errors.New("invalid Tor process or backend port")
	}
	if cfg.MaxCircuits < 1 || cfg.MaxCircuits > 128 || cfg.CircuitTimeout < 10 || cfg.CircuitTimeout > 300 || cfg.MaxStreamsPerCircuit < 10 || cfg.MaxStreamsPerCircuit > 500 || cfg.NumIntroPoints < 3 || cfg.NumIntroPoints > 10 || cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		return errors.New("tor configuration value is outside its supported range")
	}
	for name, value := range map[string]string{"bandwidth rate": cfg.BandwidthRate, "bandwidth burst": cfg.BandwidthBurst} {
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("invalid Tor %s", name)
		}
	}
	if strings.ContainsAny(cfg.MaxMonthlyBandwidth, "\r\n\x00") {
		return errors.New("invalid Tor monthly bandwidth limit")
	}
	return nil
}

// ValidateTorConfig checks the operator-controlled Tor settings without touching disk.
func ValidateTorConfig(cfg TorConfig) error {
	return validateTorConfig(cfg, TorFiles{
		DataDir:         "tor-data",
		HiddenService:   "tor-data/site",
		ControlPortFile: "tor-data/control_port",
		PID:             1,
		BackendPort:     64000,
	})
}

// EnsureTorFiles creates private Tor runtime directories before writing files.
func EnsureTorFiles(dirs Paths) error {
	if dirs.Config == "" || dirs.Data == "" {
		return errors.New("tor config and data directories are required")
	}
	for _, path := range []string{filepath.Join(dirs.Config, "tor"), filepath.Join(dirs.Data, "tor"), filepath.Join(dirs.Data, "tor", "site")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create Tor directory: %w", err)
		}
		if err := enforceTorPrivate(path, 0o700); err != nil {
			return fmt.Errorf("secure Tor directory: %w", err)
		}
	}
	return nil
}

// WriteTorConfig atomically replaces torrc with private permissions.
func WriteTorConfig(path, contents string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("tor config path is required")
	}
	return writePrivateTorFile(path, []byte(contents))
}

func writePrivateTorFile(path string, contents []byte) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("tor file path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create Tor file directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tor-private-*")
	if err != nil {
		return fmt.Errorf("create temporary Tor file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("secure temporary Tor file: %w", err)
	}
	if _, err := tmp.Write(contents); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write Tor file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync Tor file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close Tor file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace Tor file: %w", err)
	}
	return enforceTorPrivate(path, 0o600)
}

func enforceTorPrivate(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != mode {
		if err := os.Chmod(path, mode); err != nil && (!errors.Is(err, fs.ErrPermission) || info.Mode().Perm()&0o077 != 0) {
			return fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	if info.IsDir() {
		probe, err := os.CreateTemp(path, ".probe-*")
		if err != nil {
			return fmt.Errorf("%s is not writable by the server: %w", path, err)
		}
		probePath := probe.Name()
		if err := probe.Close(); err != nil {
			_ = os.Remove(probePath)
			return err
		}
		return os.Remove(probePath)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("%s is not usable by the server: %w", path, err)
	}
	return f.Close()
}
