package overlay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var i2pReseedCertificateDirectories = []string{
	"/usr/share/i2pd/certificates",
	"/var/lib/i2pd/certificates",
	"/usr/local/share/i2pd/certificates",
}

func firstExistingI2PCertificateDirectory(candidates []string) (string, error) {
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: checked %s", ErrI2PReseedCertificatesUnavailable, strings.Join(candidates, ", "))
}

func i2pdConfig(samPort int, certsDir string) string {
	return fmt.Sprintf(`daemon = false
ipv4 = true
ipv6 = false
notransit = true
floodfill = false
certsdir = %s
log = stdout
loglevel = warn

[http]
enabled = false
[httpproxy]
enabled = false
[socksproxy]
enabled = false
[sam]
enabled = true
address = 127.0.0.1
port = %d
[bob]
enabled = false
[i2cp]
enabled = false
[i2pcontrol]
enabled = false
[upnp]
enabled = false
`, certsDir, samPort)
}

func (s *I2PService) startI2PD(binary string) (string, error) {
	certsDir, err := firstExistingI2PCertificateDirectory(i2pReseedCertificateDirectories)
	if err != nil {
		return "", err
	}
	for attempt := 0; ; attempt++ {
		address, err := s.startI2PDAttempt(binary, certsDir)
		if err == nil || !errors.Is(err, errI2PSAMReadinessTimeout) {
			return address, err
		}
		delay, retry := i2pSAMReadinessRetryDelay(attempt)
		if !retry {
			return "", fmt.Errorf("%w: %v", ErrI2PStartupRetriesExhausted, err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return "", s.ctx.Err()
		case <-timer.C:
		}
	}
}

var errI2PSAMReadinessTimeout = errors.New("i2pd SAM readiness timeout")

func (s *I2PService) startI2PDAttempt(binary string, certsDir string) (string, error) {
	configDir := filepath.Join(s.paths.Config, "i2p")
	dataDir := filepath.Join(s.paths.Data, "i2p")
	configPath := filepath.Join(configDir, "i2pd.conf")
	tunnelConfig := filepath.Join(configDir, "tunnels.conf")
	tunnelDir := filepath.Join(configDir, "tunnels.d")
	pidPath := filepath.Join(dataDir, "i2pd.pid")
	if err := reapStaleI2PD(pidPath, binary); err != nil {
		return "", err
	}
	samPort, err := unusedPort()
	if err != nil {
		return "", err
	}
	if err := atomicPrivateWrite(configPath, []byte(i2pdConfig(samPort, certsDir))); err != nil {
		return "", fmt.Errorf("write i2pd.conf: %w", err)
	}
	if err := atomicPrivateWrite(tunnelConfig, nil); err != nil {
		return "", fmt.Errorf("write tunnels.conf: %w", err)
	}
	if err := os.RemoveAll(tunnelDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(tunnelDir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(tunnelDir, 0o700); err != nil {
		return "", err
	}
	cmd := exec.Command(binary, "--conf", configPath, "--tunconf", tunnelConfig, "--tunnelsdir", tunnelDir, "--datadir", dataDir, "--pidfile", pidPath)
	protocolLog := newProtocolLogWriter("protocol.i2p.daemon")
	cmd.Stdout, cmd.Stderr = protocolLog, protocolLog
	setParentDeathSignal(cmd)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start dedicated i2pd: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		protocolLog.Flush()
		close(exited)
	}()
	s.i2pd, s.i2pdExited = cmd, exited
	address := fmt.Sprintf("127.0.0.1:%d", samPort)
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		conn, _, probeErr := samDial(ctx, address)
		cancel()
		if probeErr == nil {
			_ = conn.Close()
			return address, nil
		}
		select {
		case <-exited:
			return "", fmt.Errorf("i2pd exited before SAM became ready: %v", cmd.ProcessState)
		case <-s.ctx.Done():
			stopI2PD(cmd, exited)
			return "", s.ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			stopI2PD(cmd, exited)
			return "", fmt.Errorf("%w: inspect protocol.i2p.daemon", errI2PSAMReadinessTimeout)
		}
	}
}

func unusedPort() (int, error) {
	listener, port, err := allocateBackendListener()
	if err != nil {
		return 0, err
	}
	_ = listener.Close()
	return port, nil
}

func atomicPrivateWrite(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".i2p-config-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}
