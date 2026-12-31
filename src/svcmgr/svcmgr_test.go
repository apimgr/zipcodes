package svcmgr

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUninstallConfirmationUsesSelectedLanguage(t *testing.T) {
	oldStdin, oldStderr := os.Stdin, os.Stderr
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		closeTestPipe(t, stdinRead)
		closeTestPipe(t, stdinWrite)
		t.Fatal(err)
	}
	os.Stdin, os.Stderr = stdinRead, stderrWrite
	t.Cleanup(func() {
		os.Stdin, os.Stderr = oldStdin, oldStderr
		closeTestPipe(t, stdinRead)
		closeTestPipe(t, stdinWrite)
		closeTestPipe(t, stderrRead)
		closeTestPipe(t, stderrWrite)
	})
	if _, err := stdinWrite.WriteString("n\n"); err != nil {
		t.Fatal(err)
	}
	closeTestPipe(t, stdinWrite)
	stdinWrite = nil

	err = UninstallWithPaths(UninstallPaths{}, "es")
	if err == nil || err.Error() != serviceMessage("es", "service_uninstall_cancelled", nil) {
		t.Fatalf("UninstallWithPaths() error = %v, want localized cancellation", err)
	}
	if err := stderrWrite.Close(); err != nil {
		t.Fatal(err)
	}
	stderrWrite = nil
	prompt, err := io.ReadAll(stderrRead)
	if err != nil {
		t.Fatal(err)
	}
	wantPrompt := serviceMessage("es", "service_uninstall_confirm", nil)
	if string(prompt) != wantPrompt {
		t.Fatalf("uninstall prompt = %q, want %q", prompt, wantPrompt)
	}
}

func TestSystemdInstallPathsAddOnlyEffectiveWritableDirectories(t *testing.T) {
	content := "Environment=CONFIG_DIR=/etc/apimgr/zipcodes\nEnvironment=DATA_DIR=/var/lib/apimgr/zipcodes\nEnvironment=HOME=/var/lib/apimgr/zipcodes\nProtectSystem=true\nExecReload=/bin/kill -HUP $MAINPID\nReadWritePaths=-/usr/local/bin\n"
	paths := SystemdInstallPaths{
		ConfigDir: "/etc/custom/zipcodes", DataDir: "/srv/zipcodes/data",
		DatabaseDir: "/srv/zipcodes/data/database", BackupDir: "/mnt/archive/zipcodes",
		DatabaseDirEnv: "/srv/zipcodes/data/database",
	}
	updated, err := applySystemdInstallPaths(content, paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		`Environment="CONFIG_DIR=/etc/custom/zipcodes"`,
		`Environment="DATA_DIR=/srv/zipcodes/data"`,
		`Environment="HOME=/srv/zipcodes/data"`,
		`Environment="DATABASE_DIR=/srv/zipcodes/data/database"`,
		`Environment="BACKUP_DIR=/mnt/archive/zipcodes"`,
		`ExecStartPre=+/usr/bin/install -d -m 0755 "/etc/custom/zipcodes"`,
		`ReadWritePaths="-/etc/custom/zipcodes"`,
		`ExecStartPre=+/usr/bin/install -d -m 0755 "/srv/zipcodes/data"`,
		`ReadWritePaths="-/srv/zipcodes/data"`,
		`ExecStartPre=+/usr/bin/install -d -m 0755 "/mnt/archive/zipcodes"`,
		`ReadWritePaths="-/mnt/archive/zipcodes"`,
		"ProtectSystem=true",
	} {
		if !strings.Contains(updated, required) {
			t.Errorf("systemd unit lacks %q:\n%s", required, updated)
		}
	}
	if strings.Contains(updated, `ReadWritePaths="-/srv/zipcodes/data/database"`) {
		t.Fatal("nested database path duplicated the broader effective data-directory grant")
	}
}

func TestServiceDefinitionsSetHomeToResolvedDataDirectory(t *testing.T) {
	unit, err := systemdServiceContent(SystemdInstallPaths{DataDir: "/srv/zip codes/data"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unit, `Environment="HOME=/srv/zip codes/data"`) {
		t.Fatalf("systemd unit does not set HOME to the resolved data directory:\n%s", unit)
	}

	openRC := openRCServiceContent("/srv/zip codes/data")
	if !strings.Contains(openRC, "export HOME='/srv/zip codes/data'") {
		t.Fatalf("OpenRC script does not safely set HOME to the resolved data directory:\n%s", openRC)
	}

	openRC = openRCServiceContent("/srv/operator's data")
	if !strings.Contains(openRC, `export HOME='/srv/operator'"'"'s data'`) {
		t.Fatalf("OpenRC script does not safely quote an apostrophe in the data directory:\n%s", openRC)
	}
}

func TestSystemdInstallPathsKeepDefaultsAndRejectUnsafeExceptions(t *testing.T) {
	defaults := SystemdInstallPaths{
		ConfigDir: "/etc/apimgr/zipcodes", DataDir: "/var/lib/apimgr/zipcodes",
		DatabaseDir: "/var/lib/apimgr/zipcodes/db", BackupDir: "/mnt/Backups/apimgr/zipcodes",
	}
	if extras, err := systemdWritablePathExtras(defaults); err != nil || len(extras) != 0 {
		t.Fatalf("default writable path extras = %#v, %v; want none", extras, err)
	}
	for _, unsafe := range []SystemdInstallPaths{
		{DatabaseDir: "/"},
		{BackupDir: "/srv"},
		{BackupDir: "/home/operator/backups"},
	} {
		if _, err := systemdWritablePathExtras(unsafe); err == nil {
			t.Errorf("unsafe writable paths %#v were accepted", unsafe)
		}
	}
	if _, err := systemdEnvironmentLine("BACKUP_DIR", "/mnt/backups\nReadWritePaths=/"); err == nil {
		t.Fatal("systemd environment line accepted newline injection")
	}
}

func TestSystemdPathWordsEscapeSpacesAndSpecifiers(t *testing.T) {
	word, err := systemdQuoteWord("/srv/zip codes/100%/db")
	if err != nil {
		t.Fatal(err)
	}
	if word != `"/srv/zip codes/100%%/db"` {
		t.Fatalf("systemd word = %q", word)
	}
}

func TestUninstallKeepsDataWhenSystemdDisableFails(t *testing.T) {
	root := t.TempDir()
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	systemctl := "#!/bin/sh\ncase \"$1\" in\n  show) printf 'inactive\\n' ;;\n  stop) exit 0 ;;\n  *) exit 0 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(commandDir, "systemctl"), []byte(systemctl), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	installRoot = root
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(name string, args ...string) error {
		if name == "systemctl" && len(args) > 0 && args[0] == "disable" {
			return errors.New("permission denied")
		}
		return exec.Command(name, args...).Run()
	}
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})

	serviceFile := rootedPath("/etc/systemd/system/zipcodes.service")
	if err := os.MkdirAll(filepath.Dir(serviceFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceFile, []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = stdinRead
	t.Cleanup(func() {
		os.Stdin = oldStdin
		closeTestPipe(t, stdinRead)
		closeTestPipe(t, stdinWrite)
	})
	if _, err := stdinWrite.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	closeTestPipe(t, stdinWrite)
	stdinWrite = nil

	err = UninstallWithPaths(UninstallPaths{Config: configDir})
	if err == nil || !strings.Contains(err.Error(), "disable systemd service") {
		t.Fatalf("UninstallWithPaths() error = %v, want systemd disable failure", err)
	}
	if _, err := os.Stat(configDir); err != nil {
		t.Fatalf("uninstall removed config after disable failure: %v", err)
	}
	if _, err := os.Stat(serviceFile); err != nil {
		t.Fatalf("uninstall removed service file after disable failure: %v", err)
	}
}

func TestSystemdUninstallReportsDaemonReloadFailure(t *testing.T) {
	root := t.TempDir()
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	systemctl := "#!/bin/sh\nif [ \"$1\" = show ]; then printf 'inactive\\n'; fi\n"
	if err := os.WriteFile(filepath.Join(commandDir, "systemctl"), []byte(systemctl), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldRoot, oldRun := installRoot, serviceCommandRun
	installRoot = root
	reloadErr := errors.New("daemon-reload failed")
	serviceCommandRun = func(name string, args ...string) error {
		if name == "systemctl" && len(args) == 1 && args[0] == "daemon-reload" {
			return reloadErr
		}
		return nil
	}
	t.Cleanup(func() { installRoot, serviceCommandRun = oldRoot, oldRun })

	serviceFile := rootedPath("/etc/systemd/system/zipcodes.service")
	if err := os.MkdirAll(filepath.Dir(serviceFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceFile, []byte("[Unit]\\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := uninstallSystemd("en"); !errors.Is(err, reloadErr) {
		t.Fatalf("uninstallSystemd() error = %v, want wrapped daemon-reload failure", err)
	}
}

func closeTestPipe(t *testing.T, pipe *os.File) {
	t.Helper()
	if pipe != nil {
		if err := pipe.Close(); err != nil {
			t.Errorf("close test pipe: %v", err)
		}
	}
}

func TestServiceSuccessMessagesInterpolateValues(t *testing.T) {
	got := serviceMessage("es", "service_systemd_install_success", map[string]any{
		"service_path": "/etc/systemd/system/zipcodes.service",
		"binary_path":  "/usr/local/bin/zipcodes",
		"name":         "zipcodes",
	})
	for _, want := range []string{"/etc/systemd/system/zipcodes.service", "/usr/local/bin/zipcodes", "zipcodes"} {
		if !strings.Contains(got, want) {
			t.Fatalf("localized service message %q does not contain %q", got, want)
		}
	}
}

func TestServiceIdentityAndCopy(t *testing.T) {
	if GetBinaryPath() == "" {
		t.Fatal("binary path is empty")
	}
	if got := DetectServiceManager(); got < ServiceUnknown || got > ServiceSysV {
		t.Fatalf("unknown manager enum %d", got)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	destination := filepath.Join(dir, "nested", "binary")
	if err := os.WriteFile(source, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyBinary(source, destination); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "payload" {
		t.Fatalf("copied content = %q, %v", got, err)
	}
	if err := copyBinary(filepath.Join(dir, "missing"), filepath.Join(dir, "out")); err == nil {
		t.Fatal("copyBinary accepted missing source")
	}
}

func TestCurrentServiceStatusUsesManagerAndInstallState(t *testing.T) {
	previousRoot := installRoot
	previousManager := detectServiceManager
	previousExists := servicePathExists
	previousEUID := serviceEUID
	previousOutput := serviceStatusOutput
	t.Cleanup(func() {
		installRoot = previousRoot
		detectServiceManager = previousManager
		servicePathExists = previousExists
		serviceEUID = previousEUID
		serviceStatusOutput = previousOutput
	})
	root := t.TempDir()
	installRoot = root
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	servicePathExists = func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	serviceEUID = func() int { return 0 }
	unit := rootedPath(filepath.Join("/etc/systemd/system", appName+".service"))
	if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte("[Service]"), 0o600); err != nil {
		t.Fatal(err)
	}
	serviceStatusOutput = func(name string, args ...string) ([]byte, error) {
		if len(args) == 2 && args[0] == "is-active" {
			return []byte("active\n"), nil
		}
		if len(args) == 2 && args[0] == "is-enabled" {
			return []byte("enabled\n"), nil
		}
		return nil, errors.New("unexpected service-manager query")
	}
	status := CurrentServiceStatus("")
	if !status.Installed || status.State != "running" || !status.AutoStart || status.PID != 0 {
		t.Fatalf("service status = %+v", status)
	}
	serviceStatusOutput = func(name string, args ...string) ([]byte, error) {
		if len(args) == 2 && args[0] == "is-active" {
			return []byte("inactive\n"), errors.New("inactive")
		}
		if len(args) == 2 && args[0] == "is-enabled" {
			return []byte("disabled\n"), errors.New("disabled")
		}
		return nil, errors.New("unexpected service-manager query")
	}
	status = CurrentServiceStatus("")
	if !status.Installed || status.State != "disabled" || status.AutoStart || status.PID != 0 {
		t.Fatalf("disabled service status = %+v", status)
	}
}

func TestValidateExistingServiceAccount(t *testing.T) {
	tests := []struct {
		name    string
		uid     int
		gid     int
		shell   string
		wantErr bool
	}{
		{name: "system account can have different uid and gid", uid: 200, gid: 450, shell: "/usr/sbin/nologin"},
		{name: "false shell is non-login", uid: 999, gid: 998, shell: "/bin/false"},
		{name: "root uid rejected", uid: 0, gid: 0, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "root group rejected", uid: 1, gid: 0, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "human uid rejected", uid: 1000, gid: 100, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "human primary group rejected", uid: 100, gid: 1000, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "login shell rejected", uid: 100, gid: 100, shell: "/bin/bash", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateExistingServiceAccount(test.uid, test.gid, test.shell)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateExistingServiceAccount() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestServiceIDRangeByPlatform(t *testing.T) {
	tests := []struct {
		platform string
		minID    int
		maxID    int
	}{
		{platform: "darwin", minID: 200, maxID: 399},
		{platform: "linux", minID: 200, maxID: 899},
		{platform: "freebsd", minID: 200, maxID: 899},
	}
	for _, test := range tests {
		t.Run(test.platform, func(t *testing.T) {
			minID, maxID := serviceIDRange(test.platform)
			if minID != test.minID || maxID != test.maxID {
				t.Fatalf("serviceIDRange(%q) = %d-%d, want %d-%d", test.platform, minID, maxID, test.minID, test.maxID)
			}
		})
	}
}

func TestServiceAccountHomeIsDataDirectory(t *testing.T) {
	for _, test := range []struct {
		platform string
		want     string
	}{
		{platform: "linux", want: "/var/lib/apimgr/zipcodes"},
		{platform: "darwin", want: "/Library/Application Support/apimgr/zipcodes/data"},
		{platform: "freebsd", want: "/var/db/apimgr/zipcodes"},
	} {
		t.Run(test.platform, func(t *testing.T) {
			if got := serviceAccountHomeDirectory(test.platform); got != test.want {
				t.Fatalf("service account home = %q, want data directory %q", got, test.want)
			}
		})
	}
}

func TestLegacyMacOSServiceAccountReassignsOnlyItsFilesAndWarnsOnce(t *testing.T) {
	oldRoot := installRoot
	oldLookup := serviceLegacyAccount
	oldOwner := serviceLegacyOwnerUID
	oldChown := serviceLegacyChown
	oldLogOutput := log.Writer()
	installRoot = t.TempDir()
	var changed []string
	var warnings bytes.Buffer
	serviceLegacyAccount = func() (*user.User, error) {
		return &user.User{Username: "_zipcodes", Uid: "1234"}, nil
	}
	serviceLegacyOwnerUID = func(os.FileInfo) (int, bool) { return 1234, true }
	serviceLegacyChown = func(path string, uid, gid int) error {
		if uid != 200 || gid != 200 {
			t.Fatalf("chown(%q) = %d:%d, want canonical 200:200", path, uid, gid)
		}
		changed = append(changed, path)
		return nil
	}
	log.SetOutput(&warnings)
	t.Cleanup(func() {
		installRoot = oldRoot
		serviceLegacyAccount = oldLookup
		serviceLegacyOwnerUID = oldOwner
		serviceLegacyChown = oldChown
		log.SetOutput(oldLogOutput)
	})

	configRoot := rootedPath("/Library/Application Support/apimgr/zipcodes")
	cacheRoot := rootedPath("/Library/Caches/apimgr/zipcodes")
	logsRoot := rootedPath("/Library/Logs/apimgr/zipcodes")
	for _, path := range []string{
		filepath.Join(configRoot, "data", "nested", "record.db"),
		filepath.Join(cacheRoot, "cache.db"),
		filepath.Join(logsRoot, "server.log"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(installRoot, "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(configRoot, "data", "linked")
	symlinkCreated := os.Symlink(outside, symlinkPath) == nil

	if err := migrateLegacyMacOSServiceAccount(200, 200); err != nil {
		t.Fatalf("migrate legacy account: %v", err)
	}
	if len(changed) == 0 {
		t.Fatal("legacy-owned application entries were not reassigned")
	}
	for _, path := range changed {
		if symlinkCreated && path == symlinkPath {
			t.Fatalf("symlink path %q was passed to chown", path)
		}
	}
	if got := strings.Count(warnings.String(), "WARNING legacy macOS service account \"_zipcodes\""); got != 1 {
		t.Fatalf("legacy account warning count = %d, want 1: %s", got, warnings.String())
	}
}

func TestOpenRCStatusIsActive(t *testing.T) {
	tests := []struct {
		name   string
		output string
		active bool
	}{
		{name: "started", output: " * status: started\n", active: true},
		{name: "stopped", output: " * status: stopped\n"},
		{name: "unavailable", output: "service zipcodes does not exist"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := openRCStatusIsActive([]byte(test.output)); got != test.active {
				t.Fatalf("openRCStatusIsActive() = %t, want %t", got, test.active)
			}
		})
	}
}

func TestOpenRCUninstallStopsBeforeRemovingService(t *testing.T) {
	root := t.TempDir()
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	command := "#!/bin/sh\nif [ \"$2\" = status ]; then printf ' * status: started\\n'; exit 0; fi\nif [ \"$2\" = stop ]; then exit 1; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(commandDir, "rc-service"), []byte(command), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldRoot, oldRun := installRoot, serviceCommandRun
	installRoot = root
	serviceCommandRun = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
	t.Cleanup(func() { installRoot, serviceCommandRun = oldRoot, oldRun })
	serviceFile := rootedPath("/etc/init.d/zipcodes")
	if err := os.MkdirAll(filepath.Dir(serviceFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceFile, []byte("#!/sbin/openrc-run\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := uninstallOpenRC(); err == nil || !strings.Contains(err.Error(), "stop OpenRC service") {
		t.Fatalf("uninstallOpenRC() error = %v, want stop failure", err)
	}
	if _, err := os.Stat(serviceFile); err != nil {
		t.Fatalf("uninstall removed active OpenRC service definition: %v", err)
	}
}

func TestSysVUninstallStopsAndVerifiesBeforeRemovingService(t *testing.T) {
	for _, test := range []struct {
		name       string
		initial    string
		stopFails  bool
		stopNoop   bool
		wantErr    string
		wantEvents string
	}{
		{name: "running service stops before disable", initial: "running", wantEvents: "stop\ndisable\n"},
		{name: "stopped service skips stop", initial: "stopped", wantEvents: "disable\n"},
		{name: "stop failure preserves service", initial: "running", stopFails: true, wantErr: "stop SysV service", wantEvents: "stop\n"},
		{name: "unknown status preserves service", initial: "unknown", wantErr: "check SysV service state"},
		{name: "stopped text with success exit is rejected", initial: "stopped-zero", wantErr: "check SysV service state"},
		{name: "service that ignores stop is preserved", initial: "running", stopNoop: true, wantErr: "remained active", wantEvents: "stop\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			commandDir := filepath.Join(root, "commands")
			if err := os.MkdirAll(commandDir, 0o755); err != nil {
				t.Fatal(err)
			}
			stateFile := filepath.Join(root, "state")
			eventsFile := filepath.Join(root, "events")
			if err := os.WriteFile(stateFile, []byte(test.initial), 0o600); err != nil {
				t.Fatal(err)
			}
			serviceScript := "#!/bin/sh\nif [ \"$2\" != status ]; then printf '%s\\n' \"$2\" >> \"$EVENTS_FILE\"; fi\ncase \"$2\" in\n  status)\n    case \"$(cat \"$STATE_FILE\")\" in\n      running) printf 'zipcodes is running (pid 123)\\n'; exit 0 ;;\n      stopped) printf 'zipcodes is stopped\\n'; exit 3 ;;\n      stopped-zero) printf 'zipcodes is stopped\\n'; exit 0 ;;\n      *) printf 'unknown status\\n'; exit 0 ;;\n    esac ;;\n  stop)\n    if [ \"$STOP_FAIL\" = 1 ]; then exit 1; fi\n    if [ \"$STOP_NOOP\" != 1 ]; then printf 'stopped' > \"$STATE_FILE\"; fi ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(commandDir, "service"), []byte(serviceScript), 0o755); err != nil {
				t.Fatal(err)
			}
			updateScript := "#!/bin/sh\nprintf 'disable\\n' >> \"$EVENTS_FILE\"\n"
			if err := os.WriteFile(filepath.Join(commandDir, "update-rc.d"), []byte(updateScript), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("STATE_FILE", stateFile)
			t.Setenv("EVENTS_FILE", eventsFile)
			if test.stopFails {
				t.Setenv("STOP_FAIL", "1")
			}
			if test.stopNoop {
				t.Setenv("STOP_NOOP", "1")
			}
			oldRoot, oldAvailable, oldRun := installRoot, serviceCommandAvailable, serviceCommandRun
			oldTimeout, oldInterval := sysVStopTimeout, sysVStopPollInterval
			installRoot = root
			serviceCommandAvailable = func(name string) bool { return name == "update-rc.d" }
			serviceCommandRun = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
			if test.stopNoop {
				sysVStopTimeout = 5 * time.Millisecond
				sysVStopPollInterval = time.Millisecond
			}
			t.Cleanup(func() {
				installRoot, serviceCommandAvailable, serviceCommandRun = oldRoot, oldAvailable, oldRun
				sysVStopTimeout, sysVStopPollInterval = oldTimeout, oldInterval
			})
			serviceFile := rootedPath("/etc/init.d/zipcodes")
			if err := os.MkdirAll(filepath.Dir(serviceFile), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(serviceFile, []byte("#!/bin/sh\\n"), 0o755); err != nil {
				t.Fatal(err)
			}

			err := uninstallSysV()
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("uninstallSysV() error = %v, want error containing %q", err, test.wantErr)
				}
				if _, statErr := os.Stat(serviceFile); statErr != nil {
					t.Fatalf("uninstall removed service after failed stop/status: %v", statErr)
				}
			} else {
				if err != nil {
					t.Fatalf("uninstallSysV(): %v", err)
				}
				if _, statErr := os.Stat(serviceFile); !os.IsNotExist(statErr) {
					t.Fatalf("service file remains after uninstall: stat error = %v", statErr)
				}
			}
			events, readErr := os.ReadFile(eventsFile)
			if readErr != nil && test.wantEvents != "" {
				t.Fatalf("read command events: %v", readErr)
			}
			if string(events) != test.wantEvents {
				t.Fatalf("command events = %q, want %q", events, test.wantEvents)
			}
		})
	}
}

func TestS6UninstallStopsBeforeRemovingService(t *testing.T) {
	root := t.TempDir()
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(commandDir, "s6-svstat"), []byte("#!/bin/sh\nprintf 'up (pid 123) 1 second\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(commandDir, "s6-svc"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldRoot, oldScanDir, oldRun := installRoot, serviceS6ScanDirectory, serviceCommandRun
	installRoot = root
	scanDir := filepath.Join(root, "run", "service")
	serviceS6ScanDirectory = func() string { return scanDir }
	serviceCommandRun = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
	t.Cleanup(func() { installRoot, serviceS6ScanDirectory, serviceCommandRun = oldRoot, oldScanDir, oldRun })
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	definition := rootedPath("/etc/s6/sv/zipcodes/run")
	if err := os.MkdirAll(filepath.Dir(definition), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(definition, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	serviceLink := filepath.Join(scanDir, appName)
	if err := os.Symlink(filepath.Dir(definition), serviceLink); err != nil {
		t.Fatal(err)
	}
	if err := uninstallS6(); err == nil || !strings.Contains(err.Error(), "stop s6 service") {
		t.Fatalf("uninstallS6() error = %v, want stop failure", err)
	}
	for _, path := range []string{serviceLink, definition} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("uninstall removed active s6 service path %q: %v", path, err)
		}
	}
}

func TestUninstallUserSystemdStopsBeforeRemovingData(t *testing.T) {
	root := t.TempDir()
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	systemctl := "#!/bin/sh\ncase \"$2\" in\n  show) printf 'active\\n' ;;\n  stop) exit 1 ;;\n  *) exit 0 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(commandDir, "systemctl"), []byte(systemctl), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	oldRoot, oldManager, oldEUID := installRoot, detectServiceManager, serviceEUID
	installRoot = root
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	serviceEUID = func() int { return 1000 }
	t.Cleanup(func() { installRoot, detectServiceManager, serviceEUID = oldRoot, oldManager, oldEUID })
	serviceFile := filepath.Join(home, ".config", "systemd", "user", "zipcodes.service")
	if err := os.MkdirAll(filepath.Dir(serviceFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceFile, []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = stdinRead
	t.Cleanup(func() {
		os.Stdin = oldStdin
		closeTestPipe(t, stdinRead)
		closeTestPipe(t, stdinWrite)
	})
	if _, err := stdinWrite.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	closeTestPipe(t, stdinWrite)
	stdinWrite = nil

	err = UninstallWithPaths(UninstallPaths{Config: configDir})
	if err == nil || !strings.Contains(err.Error(), "remained active after stop") {
		t.Fatalf("UninstallWithPaths() error = %v, want active user systemd stop failure", err)
	}
	for _, path := range []string{configDir, serviceFile} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("uninstall removed %q while service remained active: %v", path, err)
		}
	}
}

func TestSystemdServiceActive(t *testing.T) {
	tests := []struct {
		state  string
		active bool
	}{
		{state: "active", active: true},
		{state: "inactive"},
		{state: "failed"},
		{state: ""},
	}
	for _, test := range tests {
		t.Run(test.state, func(t *testing.T) {
			if got := systemdActiveState([]byte(test.state)); got != test.active {
				t.Fatalf("systemd active state = %t, want %t", got, test.active)
			}
		})
	}
}

func TestDefaultUninstallPathsUseInstalledSystemPathsInContainer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("system uninstall paths require a root test process")
	}
	root := t.TempDir()
	serviceFile := filepath.Join(root, "etc", "init.d", appName)
	if err := os.MkdirAll(filepath.Dir(serviceFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceFile, []byte("#!/sbin/openrc-run\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldManager, oldPathExists := installRoot, detectServiceManager, servicePathExists
	installRoot = root
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	servicePathExists = func(path string) bool { _, err := os.Stat(path); return err == nil }
	t.Cleanup(func() {
		installRoot, detectServiceManager, servicePathExists = oldRoot, oldManager, oldPathExists
	})
	t.Setenv("CONFIG_DIR", "")
	t.Setenv("DATA_DIR", "")
	t.Setenv("CACHE_DIR", "")
	t.Setenv("LOG_DIR", "")
	t.Setenv("DATABASE_DIR", "")
	t.Setenv("BACKUP_DIR", "")

	paths := DefaultUninstallPaths()
	want := UninstallPaths{
		Config:   "/etc/apimgr/zipcodes",
		Data:     "/var/lib/apimgr/zipcodes",
		Database: "/var/lib/apimgr/zipcodes/db",
		Cache:    "/var/cache/apimgr/zipcodes",
		Logs:     "/var/log/apimgr/zipcodes",
		Backup:   "/mnt/Backups/apimgr/zipcodes",
		PID:      "/var/run/apimgr/zipcodes/zipcodes.pid",
	}
	if paths != want {
		t.Fatalf("DefaultUninstallPaths() = %+v, want %+v", paths, want)
	}
}

func TestInstallersWriteOnlyUnderConfiguredRoot(t *testing.T) {
	root := t.TempDir()
	oldRoot := installRoot
	installRoot = root
	t.Cleanup(func() { installRoot = oldRoot })

	binDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	commandLog := filepath.Join(root, "commands.log")
	command := "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> \"$COMMAND_LOG\"\ncase \"$(basename \"$0\")\" in\n  service)\n    if [ -n \"$SYSV_STATE_FILE\" ]; then\n      case \"$2\" in\n        start) mkdir -p \"$(dirname \"$SYSV_STATE_FILE\")\"; printf 'running' > \"$SYSV_STATE_FILE\" ;;\n        stop) printf 'stopped' > \"$SYSV_STATE_FILE\" ;;\n        status)\n          if [ \"$(cat \"$SYSV_STATE_FILE\")\" = running ]; then printf 'zipcodes is running (pid 123)\\n'; else printf 'zipcodes is stopped\\n'; exit 3; fi ;;\n      esac\n    fi ;;\n  sc.exe) printf '\\n        STATE              : 1  STOPPED\\n' ;;\n  rc-service) if [ \"$2\" = status ]; then printf ' * status: stopped\\n'; fi ;;\n  s6-svstat) printf 'down (pid 0) 0 seconds\\n' ;;\nesac\n"
	for _, name := range []string{"systemctl", "sv", "launchctl", "sc.exe", "icacls.exe", "service", "rc-update", "rc-service", "update-rc.d", "chkconfig", "s6-svscanctl", "s6-svc", "s6-svstat", "sysrc"} {
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte(command), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("COMMAND_LOG", commandLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cases := []struct {
		name    string
		manager ServiceType
		path    string
	}{
		{"systemd", ServiceSystemd, "/etc/systemd/system/zipcodes.service"},
		{"openrc", ServiceOpenRC, "/etc/init.d/zipcodes"},
		{"sysv", ServiceSysV, "/etc/init.d/zipcodes"},
		{"runit", ServiceRunit, "/etc/sv/zipcodes/run"},
		{"s6", ServiceS6, "/etc/s6/sv/zipcodes/run"},
		{"launchd", ServiceLaunchd, "/Library/LaunchDaemons/io.github.apimgr.zipcodes.plist"},
		{"windows", ServiceWindows, "/usr/local/bin/zipcodes"},
		{"bsd", ServiceBSDRC, "/usr/local/etc/rc.d/zipcodes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldRoot := installRoot
			oldManager := detectServiceManager
			oldScanDirectory := serviceS6ScanDirectory
			oldRunitDirectory := serviceRunitScanDirectory
			installRoot = filepath.Join(root, tc.name)
			if err := os.MkdirAll(installRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.name == "windows" {
				t.Setenv("PROGRAMDATA", filepath.Join(installRoot, "ProgramData"))
			}
			if tc.name == "sysv" {
				stateFile := filepath.Join(installRoot, "sysv.status")
				if err := os.WriteFile(stateFile, []byte("stopped"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SYSV_STATE_FILE", stateFile)
			} else {
				t.Setenv("SYSV_STATE_FILE", "")
			}
			detectServiceManager = func() ServiceType { return tc.manager }
			serviceRunitScanDirectory = func() string { return rootedPath("/var/service") }
			serviceS6ScanDirectory = func() string { return rootedPath("/run/service") }
			if err := os.MkdirAll(serviceS6ScanDirectory(), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				installRoot = oldRoot
				detectServiceManager = oldManager
				serviceRunitScanDirectory = oldRunitDirectory
				serviceS6ScanDirectory = oldScanDirectory
			})
			if err := Install(); err != nil {
				t.Fatalf("install: %v", err)
			}
			path := rootedPath(tc.path)
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("installed artifact %q: %v", path, err)
			}
			if tc.name != "windows" {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read service file %q: %v", path, err)
				}
				content := string(data)
				required := map[string][]string{
					"systemd": {"ProtectSystem=true", "ReadWritePaths=-/usr/local/bin", "ExecStartPre=+", "binary starts as root", "Environment=CONFIG_DIR=/etc/apimgr/zipcodes", "StandardOutput=journal", "StandardError=journal"},
					"openrc":  {"#!/sbin/openrc-run", "depend()", "command_background=true", "pidfile=\"/var/run/apimgr-zipcodes.pid\"", "retry=\"TERM/30/KILL/5\""},
					"sysv":    {"start-stop-daemon", "PIDFILE=/var/run/apimgr-zipcodes.pid", "# Provides:          zipcodes"},
					"runit":   {"#!/bin/sh"},
					"s6":      {"#!/bin/sh"},
					"launchd": {"<plist", "<key>RunAtLoad</key>", "io.github.apimgr.zipcodes"},
					"bsd":     {"/usr/sbin/daemon", "-P ${pidfile}", "_prestart"},
				}
				for _, expected := range required[tc.name] {
					if !strings.Contains(content, expected) {
						t.Errorf("%s service file lacks %q", tc.name, expected)
					}
				}
				if tc.name == "systemd" && (strings.Contains(content, "\nUser=") || strings.Contains(content, "\nGroup=")) {
					t.Error("systemd service must start elevated so the binary can bind and drop privileges")
				}
				if tc.name == "openrc" && strings.Contains(content, "command_user=") {
					t.Error("OpenRC service forces an unprivileged command user before the binary can bind and drop privileges")
				}
				if tc.name == "runit" || tc.name == "s6" {
					logRunPath := filepath.Join(filepath.Dir(path), "log", "run")
					logRun, err := os.ReadFile(logRunPath)
					if err != nil {
						t.Fatalf("read log service file %q: %v", logRunPath, err)
					}
					logCommand := "svlogd -tt /var/log/apimgr/zipcodes"
					if tc.name == "s6" {
						logCommand = "s6-log n10 s1000000 /var/log/apimgr/zipcodes"
					}
					if !strings.Contains(string(logRun), logCommand) {
						t.Errorf("%s log service file lacks %q", tc.name, logCommand)
					}
				}
			}
			targets := UninstallPaths{
				Config: rootedPath("/etc/apimgr/zipcodes"),
				Data:   rootedPath("/var/lib/apimgr/zipcodes"),
				Cache:  rootedPath("/var/cache/apimgr/zipcodes"),
				Logs:   rootedPath("/var/log/apimgr/zipcodes"),
				Backup: rootedPath("/mnt/Backups/apimgr/zipcodes"),
				PID:    rootedPath("/var/run/apimgr/zipcodes/zipcodes.pid"),
			}
			for _, directory := range []string{targets.Config, targets.Data, targets.Cache, targets.Logs, targets.Backup, filepath.Dir(targets.PID)} {
				if err := os.MkdirAll(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(targets.PID, []byte("123\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stdin, confirmation, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			oldStdin := os.Stdin
			os.Stdin = stdin
			if _, err := confirmation.WriteString("y\n"); err != nil {
				t.Fatal(err)
			}
			_ = confirmation.Close()
			uninstallErr := UninstallWithPaths(targets)
			os.Stdin = oldStdin
			_ = stdin.Close()
			if uninstallErr != nil {
				t.Fatalf("uninstall: %v", uninstallErr)
			}
			for _, directory := range []string{targets.Config, targets.Data, targets.Cache, targets.Logs, targets.Backup} {
				if _, err := os.Stat(directory); !os.IsNotExist(err) {
					t.Errorf("uninstall retained %q: %v", directory, err)
				}
			}
			if _, err := os.Stat(targets.PID); !os.IsNotExist(err) {
				t.Errorf("uninstall retained PID file %q: %v", targets.PID, err)
			}
		})
	}
	if _, err := os.Stat(commandLog); err != nil {
		t.Fatalf("service commands were not invoked: %v", err)
	}
	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(commands), "obj= NT SERVICE\\zipcodes") {
		t.Errorf("Windows service was not configured with its Virtual Service Account: %s", commands)
	}
	if !strings.Contains(string(commands), "NT SERVICE\\zipcodes:(OI)(CI)F") {
		t.Errorf("Windows service data directories were not granted to its Virtual Service Account: %s", commands)
	}
}

func TestPrepareServiceAccountRequiresLinuxAndSystemRoot(t *testing.T) {
	oldOS, oldRoot := serviceGOOS, installRoot
	t.Cleanup(func() { serviceGOOS, installRoot = oldOS, oldRoot })

	serviceGOOS = "darwin"
	installRoot = t.TempDir()
	if err := PrepareServiceAccount(); err == nil || !strings.Contains(err.Error(), "alternate install root") {
		t.Fatalf("alternate-root preparation error = %v", err)
	}
}

func TestRefreshInstalledSystemdServiceRewritesOnlyWhenChanged(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	serviceEUID = func() int { return 0 }
	var calls [][]string
	serviceCommandRun = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return nil
	}
	unitPath := rootedPath("/etc/systemd/system/zipcodes.service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatal(err)
	}
	content, err := systemdServiceContent(SystemdInstallPaths{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("stale generated unit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	overridePath := rootedPath("/etc/systemd/system/zipcodes.service.d/operator.conf")
	if err := os.MkdirAll(filepath.Dir(overridePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overridePath, []byte("[Service]\nEnvironment=OPERATOR=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Fatal("installed unit does not match generated content")
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "systemctl daemon-reload" {
		t.Fatalf("service commands = %v, want only systemctl daemon-reload", calls)
	}
	if got, err := os.ReadFile(overridePath); err != nil || string(got) != "[Service]\nEnvironment=OPERATOR=1\n" {
		t.Fatalf("operator override changed: content=%q err=%v", got, err)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("unchanged unit caused extra service command: %v", calls)
	}
}

func TestRefreshInstalledSystemdServiceNeverInstallsMissingUnit(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(string, ...string) error {
		t.Fatal("missing service must not reload or install")
		return nil
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(rootedPath("/etc/systemd/system/zipcodes.service")); !os.IsNotExist(err) {
		t.Fatalf("missing unit was created: %v", err)
	}
}

func TestRefreshInstalledS6ServiceReloadsOnlyChangedGeneratedFiles(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun, oldScan := installRoot, detectServiceManager, serviceEUID, serviceCommandRun, serviceS6ScanDirectory
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun, serviceS6ScanDirectory = oldRoot, oldManager, oldEUID, oldRun, oldScan
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceS6 }
	serviceEUID = func() int { return 0 }
	scanDir := rootedPath("/run/service")
	serviceS6ScanDirectory = func() string { return scanDir }
	var calls [][]string
	serviceCommandRun = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return nil
	}
	svDir := rootedPath("/etc/s6/sv/zipcodes")
	linkPath := filepath.Join(scanDir, "zipcodes")
	if err := os.MkdirAll(filepath.Join(svDir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(svDir, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(svDir, "run"), []byte("stale run\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svDir, "log", "run"), []byte("stale log\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "s6-svscanctl -a "+scanDir {
		t.Fatalf("s6 commands = %v, want only scan rescan", calls)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("unchanged s6 definitions caused extra reload: %v", calls)
	}
}

func TestPlatformServiceAccountCommands(t *testing.T) {
	oldCommand := serviceAccountCommand
	t.Cleanup(func() { serviceAccountCommand = oldCommand })
	var calls [][]string
	serviceAccountCommand = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return nil
	}
	if err := createPlatformServiceGroup("darwin", "zipcodes", 399); err != nil {
		t.Fatal(err)
	}
	if err := createPlatformServiceUser("darwin", "zipcodes", 399, "/Library/Application Support/apimgr/zipcodes"); err != nil {
		t.Fatal(err)
	}
	if err := createPlatformServiceGroup("freebsd", "zipcodes", 899); err != nil {
		t.Fatal(err)
	}
	if err := createPlatformServiceUser("freebsd", "zipcodes", 899, "/var/db/apimgr/zipcodes"); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, call := range calls {
		lines = append(lines, strings.Join(call, " "))
	}
	all := strings.Join(lines, "\n")
	for _, expected := range []string{
		"dscl . -create /Groups/zipcodes PrimaryGroupID 399",
		"dscl . -create /Users/zipcodes UserShell /usr/bin/false",
		"dscl . -create /Users/zipcodes IsHidden 1",
		"pw groupadd -n zipcodes -g 899",
		"pw useradd -n zipcodes -u 899 -g 899 -d /var/db/apimgr/zipcodes -s /usr/sbin/nologin -c zipcodes service account",
	} {
		if !strings.Contains(all, expected) {
			t.Errorf("platform commands do not include %q", expected)
		}
	}
}

func TestUserServicePaths(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "operator")
	cases := []struct {
		manager ServiceType
		want    string
	}{
		{ServiceSystemd, filepath.Join(home, ".config", "systemd", "user", "zipcodes.service")},
		{ServiceLaunchd, filepath.Join(home, "Library", "LaunchAgents", "io.github.apimgr.zipcodes.plist")},
	}
	for _, tc := range cases {
		got, err := userServicePathForHome(tc.manager, home)
		if err != nil || got != tc.want {
			t.Errorf("userServicePathForHome(%d) = %q, %v; want %q", tc.manager, got, err, tc.want)
		}
	}
	if _, err := userServicePathForHome(ServiceOpenRC, home); err == nil {
		t.Fatal("unsupported user service manager was accepted")
	}
	for _, tc := range []struct {
		manager ServiceType
		want    string
	}{
		{ServiceSystemd, filepath.Join(home, ".local", "bin", "zipcodes")},
		{ServiceLaunchd, filepath.Join(home, "bin", "zipcodes")},
	} {
		got, err := userBinaryPath(tc.manager, home)
		if err != nil || got != tc.want {
			t.Errorf("userBinaryPath(%d) = %q, %v; want %q", tc.manager, got, err, tc.want)
		}
	}
}

func TestNonRootSystemdInstallUsesUserService(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	commandLog := filepath.Join(root, "commands.log")
	command := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$COMMAND_LOG\"\n"
	if err := os.WriteFile(filepath.Join(commandDir, "systemctl"), []byte(command), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("COMMAND_LOG", commandLog)
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldUID, oldManager := serviceEUID, detectServiceManager
	serviceEUID = func() int { return 1000 }
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	t.Cleanup(func() { serviceEUID, detectServiceManager = oldUID, oldManager })
	if err := Install(); err != nil {
		t.Fatalf("non-root systemd install: %v", err)
	}
	unit := filepath.Join(home, ".config", "systemd", "user", "zipcodes.service")
	content, err := os.ReadFile(unit)
	if err != nil {
		t.Fatalf("read user service unit: %v", err)
	}
	if !strings.Contains(string(content), "WantedBy=default.target") || !strings.Contains(string(content), filepath.Join(home, ".local", "bin", "zipcodes")) {
		t.Fatalf("unexpected user service unit: %s", content)
	}
	info, err := os.Stat(unit)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("user service mode = %v, %v; want 0600", info, err)
	}
	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatalf("read systemctl commands: %v", err)
	}
	for _, expected := range []string{"--user daemon-reload", "--user enable zipcodes", "--user start zipcodes"} {
		if !strings.Contains(string(commands), expected) {
			t.Errorf("systemd user command log lacks %q: %s", expected, commands)
		}
	}
}

func TestNonRootLaunchdInstallUsesUserAgentLifecycle(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	commandDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	commandLog := filepath.Join(root, "commands.log")
	command := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$COMMAND_LOG\"\n"
	if err := os.WriteFile(filepath.Join(commandDir, "launchctl"), []byte(command), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("COMMAND_LOG", commandLog)
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldUID, oldManager, oldOS := serviceEUID, detectServiceManager, serviceGOOS
	serviceEUID = func() int { return 1000 }
	detectServiceManager = func() ServiceType { return ServiceLaunchd }
	serviceGOOS = "darwin"
	t.Cleanup(func() { serviceEUID, detectServiceManager, serviceGOOS = oldUID, oldManager, oldOS })
	if err := Install(); err != nil {
		t.Fatalf("non-root launchd install: %v", err)
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", plistName+".plist")
	content, err := os.ReadFile(plist)
	if err != nil {
		t.Fatalf("read user LaunchAgent: %v", err)
	}
	if !strings.Contains(string(content), "<string>"+plistName+"</string>") || !strings.Contains(string(content), filepath.Join(home, "bin", "zipcodes")) {
		t.Fatalf("unexpected user LaunchAgent: %s", content)
	}
	for name, action := range map[string]func() error{"start": Start, "stop": Stop, "restart": Restart, "disable": Disable} {
		if err := action(); err != nil {
			t.Errorf("LaunchAgent %s: %v", name, err)
		}
	}
	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatalf("read launchctl commands: %v", err)
	}
	for _, expected := range []string{"enable gui/0/" + plistName, "bootstrap gui/0", "bootout gui/0/" + plistName, "kickstart -k gui/0/" + plistName, "disable gui/0/" + plistName} {
		if !strings.Contains(string(commands), expected) {
			t.Errorf("launchctl command log lacks %q: %s", expected, commands)
		}
	}
}

func TestRootedPathKeepsAbsolutePathsWithinTestRoot(t *testing.T) {
	oldRoot := installRoot
	installRoot = t.TempDir()
	t.Cleanup(func() { installRoot = oldRoot })
	path := rootedPath("/etc/apimgr/zipcodes/server.yml")
	if !filepath.IsAbs(path) || !strings.HasPrefix(path, installRoot+string(filepath.Separator)) {
		t.Fatalf("rooted path = %q, root = %q", path, installRoot)
	}
}

func TestServiceManagerControlsInvokeCommands(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "commands")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	commandLog := filepath.Join(root, "commands.log")
	command := "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> \"$COMMAND_LOG\"\n"
	for _, name := range []string{"systemctl", "sv", "launchctl", "sc.exe", "service", "rc-update", "rc-service", "update-rc.d", "chkconfig", "s6-svscanctl", "s6-svc", "s6-svstat", "sysrc"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(command), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("COMMAND_LOG", commandLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldDetector := detectServiceManager
	defer func() { detectServiceManager = oldDetector }()
	oldRunitScanDirectory := serviceRunitScanDirectory
	serviceRunitScanDirectory = func() string { return filepath.Join(root, "runit-scan") }
	if err := os.MkdirAll(serviceRunitScanDirectory(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serviceRunitScanDirectory = oldRunitScanDirectory })
	oldScanDirectory := serviceS6ScanDirectory
	serviceS6ScanDirectory = func() string { return filepath.Join(root, "scan") }
	if err := os.MkdirAll(serviceS6ScanDirectory(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serviceS6ScanDirectory = oldScanDirectory })
	for _, manager := range []ServiceType{ServiceSystemd, ServiceOpenRC, ServiceSysV, ServiceRunit, ServiceS6, ServiceLaunchd, ServiceWindows, ServiceBSDRC} {
		detectServiceManager = func() ServiceType { return manager }
		for name, action := range map[string]func() error{
			"start": Start, "stop": Stop, "restart": Restart, "reload": Reload, "disable": Disable,
		} {
			if err := action(); err != nil {
				t.Errorf("manager %d %s: %v", manager, name, err)
			}
		}
	}
	if _, err := os.Stat(commandLog); err != nil {
		t.Fatalf("service commands were not invoked: %v", err)
	}
}

func TestSuggestedStartCommandIsReadOnlyAndManagerSpecific(t *testing.T) {
	oldDetector := detectServiceManager
	oldEUID := serviceEUID
	oldRoot := installRoot
	oldScanDirectory := serviceS6ScanDirectory
	oldRunitDirectory := serviceRunitScanDirectory
	t.Cleanup(func() {
		detectServiceManager = oldDetector
		serviceEUID = oldEUID
		installRoot = oldRoot
		serviceS6ScanDirectory = oldScanDirectory
		serviceRunitScanDirectory = oldRunitDirectory
	})
	serviceEUID = func() int { return 0 }
	installRoot = "/"
	serviceS6ScanDirectory = func() string { return "/run/service" }
	serviceRunitScanDirectory = func() string { return "/etc/service" }
	for _, test := range []struct {
		manager ServiceType
		want    string
		ok      bool
	}{
		{ServiceUnknown, "", false},
		{ServiceSystemd, "systemctl start zipcodes", true},
		{ServiceOpenRC, "rc-service zipcodes start", true},
		{ServiceSysV, "service zipcodes start", true},
		{ServiceRunit, "sv start '/etc/service/zipcodes'", true},
		{ServiceS6, "s6-svc -u '/run/service/zipcodes'", true},
		{ServiceLaunchd, "launchctl load -w '/Library/LaunchDaemons/io.github.apimgr.zipcodes.plist'", true},
		{ServiceWindows, "sc.exe start zipcodes", true},
		{ServiceBSDRC, "service zipcodes start", true},
	} {
		detectServiceManager = func() ServiceType { return test.manager }
		got, ok := SuggestedStartCommand()
		if got != test.want || ok != test.ok {
			t.Errorf("SuggestedStartCommand(%d) = %q, %t; want %q, %t", test.manager, got, ok, test.want, test.ok)
		}
	}
	serviceEUID = func() int { return 1000 }
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	got, ok := SuggestedStartCommand()
	if !ok || got != "systemctl --user start zipcodes" {
		t.Fatalf("non-root user-service start suggestion = %q, %t", got, ok)
	}
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	got, ok = SuggestedStartCommand()
	if !ok || got != "sudo rc-service zipcodes start" {
		t.Fatalf("non-root system-service start suggestion = %q, %t", got, ok)
	}
	detectServiceManager = func() ServiceType { return ServiceLaunchd }
	home := filepath.Join(t.TempDir(), "home with '$value")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	got, ok = SuggestedStartCommand()
	want := "launchctl enable gui/" + strconv.Itoa(os.Getuid()) + "/" + plistName + " && launchctl bootstrap gui/" + strconv.Itoa(os.Getuid()) + " '" + strings.ReplaceAll(filepath.Join(home, "Library", "LaunchAgents", plistName+".plist"), "'", "'\\''") + "'"
	if !ok || got != want {
		t.Fatalf("non-root LaunchAgent start suggestion = %q, %t; want %q", got, ok, want)
	}
}

func TestDetectServiceManagerUsesRequiredPrecedence(t *testing.T) {
	oldOS := serviceGOOS
	oldPathExists := servicePathExists
	oldCommandAvailable := serviceCommandAvailable
	oldScanDirectory := serviceS6ScanDirectory
	t.Cleanup(func() {
		serviceGOOS = oldOS
		servicePathExists = oldPathExists
		serviceCommandAvailable = oldCommandAvailable
		serviceS6ScanDirectory = oldScanDirectory
	})
	serviceGOOS = "linux"
	paths := map[string]bool{}
	commands := map[string]bool{}
	servicePathExists = func(path string) bool { return paths[path] }
	serviceCommandAvailable = func(name string) bool { return commands[name] }
	serviceS6ScanDirectory = func() string { return "/run/s6" }
	for _, tc := range []struct {
		name    string
		paths   []string
		cmds    []string
		manager ServiceType
	}{
		{"systemd precedes other managers", []string{"/run/systemd/system", "/sbin/openrc-run", "/run/openrc"}, []string{"sv"}, ServiceSystemd},
		{"openrc precedes runit", []string{"/sbin/openrc-run", "/run/openrc"}, []string{"sv"}, ServiceOpenRC},
		{"runit precedes s6", []string{"/etc/runit"}, []string{"sv", "s6-svc"}, ServiceRunit},
		{"s6 precedes sysv", []string{"/etc/init.d/"}, []string{"s6-svc", "update-rc.d"}, ServiceS6},
		{"sysv fallback", []string{"/etc/init.d/"}, []string{"update-rc.d"}, ServiceSysV},
		{"installed systemctl does not hide running sysv", []string{"/etc/init.d/"}, []string{"systemctl", "update-rc.d"}, ServiceSysV},
		{"installed openrc without runtime is not openrc", []string{"/sbin/openrc-run", "/etc/init.d/"}, []string{"update-rc.d"}, ServiceSysV},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clear(paths)
			clear(commands)
			for _, path := range tc.paths {
				paths[path] = true
			}
			for _, command := range tc.cmds {
				commands[command] = true
			}
			if got := DetectServiceManager(); got != tc.manager {
				t.Fatalf("manager = %v, want %v", got, tc.manager)
			}
		})
	}
}

func TestUserServiceActiveUsesOnlyActiveUserManagers(t *testing.T) {
	oldManager, oldEUID, oldRun := detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		detectServiceManager, serviceEUID, serviceCommandRun = oldManager, oldEUID, oldRun
	})
	serviceEUID = func() int { return 1000 }
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	serviceCommandRun = func(name string, args ...string) error {
		if name != "systemctl" || !reflect.DeepEqual(args, []string{"--user", "is-active", "--quiet", appName}) {
			t.Fatalf("service command = %s %v", name, args)
		}
		return nil
	}
	if !UserServiceActive() {
		t.Fatal("active user systemd service was not detected")
	}
	serviceCommandRun = func(string, ...string) error { return errors.New("inactive") }
	if UserServiceActive() {
		t.Fatal("inactive user service was reported active")
	}
	serviceEUID = func() int { return 0 }
	if UserServiceActive() {
		t.Fatal("root service manager was treated as a user service")
	}
}

func TestUninstallRemovesResolvedTargetsWithoutFollowingNestedLinks(t *testing.T) {
	root := t.TempDir()
	dataTarget := filepath.Join(root, "data-target")
	if err := os.Mkdir(dataTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedTarget := filepath.Join(root, "external")
	if err := os.Mkdir(nestedTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nestedTarget, "keep.txt")
	if err := os.WriteFile(nestedFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nestedTarget, filepath.Join(dataTarget, "nested-link")); err != nil {
		t.Fatal(err)
	}
	dataLink := filepath.Join(root, "data-link")
	if err := os.Symlink(dataTarget, dataLink); err != nil {
		t.Fatal(err)
	}

	databaseTarget := filepath.Join(root, "database-target", "server.db")
	if err := os.Mkdir(filepath.Dir(databaseTarget), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(databaseTarget, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	databaseLink := filepath.Join(root, "server.db")
	if err := os.Symlink(databaseTarget, databaseLink); err != nil {
		t.Fatal(err)
	}

	pathsToRemove, err := uninstallPathsToRemove(UninstallPaths{Data: dataLink, Database: databaseLink})
	if err != nil {
		t.Fatalf("uninstallPathsToRemove() error = %v", err)
	}
	for _, want := range []string{dataTarget, dataLink, databaseTarget, databaseLink} {
		if !slices.Contains(pathsToRemove, want) {
			t.Errorf("uninstall paths %q do not include %q", pathsToRemove, want)
		}
	}
	if err := removeUninstallPaths(pathsToRemove); err != nil {
		t.Fatalf("removeUninstallPaths() error = %v", err)
	}
	for _, removed := range []string{dataTarget, dataLink, databaseTarget, databaseLink} {
		if _, err := os.Lstat(removed); !os.IsNotExist(err) {
			t.Errorf("uninstall retained %q: %v", removed, err)
		}
	}
	if data, err := os.ReadFile(nestedFile); err != nil || string(data) != "keep" {
		t.Fatalf("nested symlink target was removed or changed: data=%q err=%v", data, err)
	}
}

func TestUninstallRejectsResolvedProtectedPathTarget(t *testing.T) {
	root := t.TempDir()
	oldInstallRoot := installRoot
	installRoot = root
	t.Cleanup(func() { installRoot = oldInstallRoot })
	target := filepath.Join(root, "etc")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "config-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if _, err := uninstallPathsToRemove(UninstallPaths{Config: link}); err == nil {
		t.Fatal("uninstallPathsToRemove() accepted a symlink target covering a protected path")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("protected symlink changed: info=%v err=%v", info, err)
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatalf("protected target changed: info=%v err=%v", info, err)
	}
}

func TestUserLaunchAgentUninstallKeepsPlistWhenStopFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	servicePath, err := userServicePathForHome(ServiceLaunchd, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(servicePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(servicePath, []byte("launch agent"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldManager, oldEUID, oldRun := detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		detectServiceManager, serviceEUID, serviceCommandRun = oldManager, oldEUID, oldRun
	})
	detectServiceManager = func() ServiceType { return ServiceLaunchd }
	serviceEUID = func() int { return 501 }
	stopErr := errors.New("launchctl unavailable")
	var calls [][]string
	serviceCommandRun = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return stopErr
	}

	err = uninstallServiceManager("en")
	if !errors.Is(err, stopErr) {
		t.Fatalf("uninstallServiceManager() error = %v, want wrapped stop error", err)
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"launchctl", "bootout", launchdUserTarget()}) {
		t.Fatalf("launchctl calls = %v, want only the stop command", calls)
	}
	if data, readErr := os.ReadFile(servicePath); readErr != nil || string(data) != "launch agent" {
		t.Fatalf("LaunchAgent plist changed after stop failure: data=%q err=%v", data, readErr)
	}
}

func TestBSDUninstallKeepsServiceFileWhenStopFails(t *testing.T) {
	root := t.TempDir()
	servicePath := filepath.Join(root, "usr/local/etc/rc.d", appName)
	if err := os.MkdirAll(filepath.Dir(servicePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(servicePath, []byte("service definition"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldAvailable, oldRun := installRoot, serviceCommandAvailable, serviceCommandRun
	installRoot = root
	serviceCommandAvailable = func(name string) bool { return name == "sysrc" }
	stopErr := errors.New("service could not stop")
	var calls [][]string
	serviceCommandRun = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return stopErr
	}
	t.Cleanup(func() {
		installRoot, serviceCommandAvailable, serviceCommandRun = oldRoot, oldAvailable, oldRun
	})

	err := uninstallBSDRC("en")
	if !errors.Is(err, stopErr) {
		t.Fatalf("uninstallBSDRC() error = %v, want wrapped stop error", err)
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"service", appName, "stop"}) {
		t.Fatalf("BSD uninstall calls = %v, want only service stop", calls)
	}
	if data, readErr := os.ReadFile(servicePath); readErr != nil || string(data) != "service definition" {
		t.Fatalf("BSD service file changed after stop failure: data=%q err=%v", data, readErr)
	}
}

func TestRunitUninstallKeepsServiceFilesWhenStopFails(t *testing.T) {
	root := t.TempDir()
	svDir := filepath.Join(root, "etc/sv", appName)
	linkPath := filepath.Join(root, "var/service", appName)
	if err := os.MkdirAll(svDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svDir, "run"), []byte("run script"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(svDir, linkPath); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldRun, oldScanDirectory := installRoot, serviceCommandRun, serviceRunitScanDirectory
	installRoot = root
	serviceRunitScanDirectory = func() string { return filepath.Join(root, "var/service") }
	stopErr := errors.New("runit service could not stop")
	var calls [][]string
	serviceCommandRun = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		return stopErr
	}
	t.Cleanup(func() {
		installRoot, serviceCommandRun, serviceRunitScanDirectory = oldRoot, oldRun, oldScanDirectory
	})

	err := uninstallRunit("en")
	if !errors.Is(err, stopErr) {
		t.Fatalf("uninstallRunit() error = %v, want wrapped stop error", err)
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"sv", "stop", linkPath}) {
		t.Fatalf("runit uninstall calls = %v, want only service stop", calls)
	}
	if _, err := os.Stat(filepath.Join(svDir, "run")); err != nil {
		t.Fatalf("runit service definition changed after stop failure: %v", err)
	}
	if _, err := os.Lstat(linkPath); err != nil {
		t.Fatalf("runit service link changed after stop failure: %v", err)
	}
}

func TestRunitScanDirectoryUsesRunningScanAndOrderedFallback(t *testing.T) {
	procRoot := t.TempDir()
	processDir := filepath.Join(procRoot, "123")
	if err := os.MkdirAll(processDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmdline := append([]byte("/usr/bin/runsvdir\x00-P\x00"), []byte("/srv/runit\x00")...)
	if err := os.WriteFile(filepath.Join(processDir, "cmdline"), cmdline, 0o600); err != nil {
		t.Fatal(err)
	}
	exists := func(string) bool { return false }
	if got := runitScanDirectoryAt(procRoot, exists); got != "/srv/runit" {
		t.Fatalf("runit scan directory = %q, want process argument", got)
	}

	if err := os.RemoveAll(processDir); err != nil {
		t.Fatal(err)
	}
	available := map[string]bool{"/etc/service": true, "/service": true}
	got := runitScanDirectoryAt(procRoot, func(path string) bool { return available[path] })
	if got != "/etc/service" {
		t.Fatalf("fallback runit scan directory = %q, want first existing path /etc/service", got)
	}
}

func TestWindowsUninstallStopsBeforeDeleteAndPreservesServiceOnFailure(t *testing.T) {
	for _, test := range []struct {
		name      string
		initial   string
		stopFails bool
		wantCalls []string
		wantErr   bool
	}{
		{name: "running service stops before delete", initial: "RUNNING", wantCalls: []string{"stop", "delete"}},
		{name: "stopped service skips stop", initial: "STOPPED", wantCalls: []string{"delete"}},
		{name: "stop failure prevents delete", initial: "RUNNING", stopFails: true, wantCalls: []string{"stop"}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := test.initial
			oldStatusOutput, oldRun := serviceStatusOutput, serviceCommandRun
			serviceStatusOutput = func(name string, args ...string) ([]byte, error) {
				if !reflect.DeepEqual(append([]string{name}, args...), []string{"sc.exe", "query", appName}) {
					return nil, errors.New("unexpected service query")
				}
				code := "1"
				if state == "RUNNING" {
					code = "4"
				}
				return []byte("\n        STATE              : " + code + "  " + state + "\n"), nil
			}
			var calls []string
			serviceCommandRun = func(name string, args ...string) error {
				if name != "sc.exe" || len(args) != 2 || args[1] != appName {
					return errors.New("unexpected service command")
				}
				calls = append(calls, args[0])
				if args[0] == "stop" {
					if test.stopFails {
						return errors.New("stop denied")
					}
					state = "STOPPED"
				}
				return nil
			}
			t.Cleanup(func() { serviceStatusOutput, serviceCommandRun = oldStatusOutput, oldRun })

			err := uninstallWindows("en")
			if (err != nil) != test.wantErr {
				t.Fatalf("uninstallWindows() error = %v, wantErr %t", err, test.wantErr)
			}
			if !reflect.DeepEqual(calls, test.wantCalls) {
				t.Fatalf("Windows uninstall commands = %v, want %v", calls, test.wantCalls)
			}
		})
	}
}
