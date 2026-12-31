package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

var ErrAlreadyRunning = errors.New("already running")

// IsContainer reports whether the process is running in a known container runtime.
func IsContainer() bool {
	if isSystemServiceManagerContext() {
		return false
	}
	if strings.TrimSpace(os.Getenv("container")) != "" || strings.TrimSpace(os.Getenv("CONTAINER")) != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv", "/dev/lxc"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	if strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != "" {
		return true
	}
	if parentProcessIsContainerInit() {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		content := string(data)
		for _, indicator := range []string{"docker", "kubepods", "lxc"} {
			if strings.Contains(content, indicator) {
				return true
			}
		}
	}
	return false
}

func isSystemServiceManagerContext() bool {
	if strings.TrimSpace(os.Getenv("INVOCATION_ID")) != "" || strings.TrimSpace(os.Getenv("RC_SVCNAME")) != "" {
		return true
	}
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		if comm, err := os.ReadFile("/proc/1/comm"); err == nil && strings.TrimSpace(string(comm)) == "systemd" {
			return true
		}
	}
	if os.Getppid() == 1 {
		_, err := os.Stat("/run/openrc")
		return err == nil
	}
	return false
}

// IsServiceManagerContext reports whether a supported init service manager launched the process.
func IsServiceManagerContext() bool {
	if isSystemServiceManagerContext() || strings.TrimSpace(os.Getenv("SVDIR")) != "" || strings.TrimSpace(os.Getenv("S6_LOGGING")) != "" {
		return true
	}
	if os.Getppid() != 1 {
		return false
	}
	if runtime.GOOS == "darwin" {
		return true
	}
	for _, path := range []string{"/etc/rc.subr", "/run/openrc"} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	_, systemdErr := os.Stat("/run/systemd/system")
	_, initErr := os.Stat("/etc/init.d")
	return initErr == nil && os.IsNotExist(systemdErr)
}

func parentProcessIsContainerInit() bool {
	parent, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	parentPID := 0
	for _, line := range strings.Split(string(parent), "\n") {
		if strings.HasPrefix(line, "PPid:") {
			parentPID, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "PPid:")))
			break
		}
	}
	if parentPID < 1 {
		return false
	}
	comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(parentPID), "comm"))
	if err != nil {
		return false
	}
	name := strings.TrimSpace(string(comm))
	for _, init := range []string{"tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit", "zipcodes"} {
		if name == init {
			return true
		}
	}
	return false
}

// DefaultPIDFile returns the process PID path for the startup privilege mode.
func DefaultPIDFile(appName, dataDir string, systemMode bool) string {
	if systemMode {
		return filepath.Join(string(filepath.Separator), "var", "run", OrgName, appName, appName+".pid")
	}
	return filepath.Join(dataDir, appName+".pid")
}

// CheckPIDFile removes corrupt, stale, and PID-reused entries, and reports an
// existing process only when its executable exactly matches this server.
func CheckPIDFile(pidPath string) (bool, int, error) {
	if IsContainer() || runtime.GOOS == "windows" {
		return false, 0, nil
	}
	return checkPIDFile(pidPath)
}

// ExistingServerPIDReadOnly reports an exact matching process without modifying the PID file.
func ExistingServerPIDReadOnly(pidPath string) (bool, int, error) {
	if IsContainer() || runtime.GOOS == "windows" {
		return false, 0, nil
	}
	data, err := os.ReadFile(pidPath)
	if os.IsNotExist(err) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || !isProcessRunning(pid) || !isOurProcess(pid) {
		return false, 0, nil
	}
	return true, pid, nil
}

func checkPIDFile(pidPath string) (bool, int, error) {
	data, err := os.ReadFile(pidPath)
	if os.IsNotExist(err) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		if removeErr := os.Remove(pidPath); removeErr != nil && !os.IsNotExist(removeErr) {
			return false, 0, fmt.Errorf("remove corrupt PID file: %w", removeErr)
		}
		return false, 0, nil
	}
	if !isProcessRunning(pid) || !isOurProcess(pid) {
		if removeErr := os.Remove(pidPath); removeErr != nil && !os.IsNotExist(removeErr) {
			return false, 0, fmt.Errorf("remove stale PID file: %w", removeErr)
		}
		return false, 0, nil
	}
	return true, pid, nil
}

// WritePIDFile records the current process unless a container runtime owns it.
func WritePIDFile(pidPath string, systemMode bool) error {
	if IsContainer() || runtime.GOOS == "windows" {
		return nil
	}
	if strings.TrimSpace(pidPath) == "" {
		return fmt.Errorf("PID file path is required")
	}
	if running, pid, err := CheckPIDFile(pidPath); err != nil {
		return err
	} else if running {
		return fmt.Errorf("%w (pid %d)", ErrAlreadyRunning, pid)
	}
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o755); err != nil {
		return fmt.Errorf("create PID directory: %w", err)
	}
	mode := os.FileMode(0o600)
	if systemMode {
		mode = 0o644
	}
	file, err := os.OpenFile(pidPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create PID file: %w", err)
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		_ = os.Remove(pidPath)
		return fmt.Errorf("secure PID file: %w", err)
	}
	if _, err := fmt.Fprintf(file, "%d\n", os.Getpid()); err != nil {
		_ = file.Close()
		_ = os.Remove(pidPath)
		return fmt.Errorf("write PID file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(pidPath)
		return fmt.Errorf("close PID file: %w", err)
	}
	return nil
}

// RemovePIDFile removes this server's PID file; absence is already clean.
func RemovePIDFile(pidPath string) error {
	if IsContainer() || runtime.GOOS == "windows" || strings.TrimSpace(pidPath) == "" {
		return nil
	}
	if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove PID file: %w", err)
	}
	return nil
}
