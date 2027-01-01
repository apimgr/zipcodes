package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func TestDecodeAtRestEncryptionKey(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "valid key", value: strings.Repeat("00", 32)},
		{name: "invalid hex", value: strings.Repeat("0g", 32), wantErr: true},
		{name: "short key", value: strings.Repeat("00", 31), wantErr: true},
		{name: "long key", value: strings.Repeat("00", 33), wantErr: true},
		{name: "empty key", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			key, err := decodeAtRestEncryptionKey(test.value)
			if (err != nil) != test.wantErr {
				t.Fatalf("decodeAtRestEncryptionKey() error = %v, wantErr %t", err, test.wantErr)
			}
			if test.wantErr {
				if key != nil {
					t.Fatalf("invalid encryption key returned %d bytes", len(key))
				}
				return
			}
			if len(key) != 32 {
				t.Fatalf("decoded encryption key length = %d, want 32", len(key))
			}
		})
	}
}

func TestConfigureLoggingRoutesProtocolStreamsThroughConfiguredFiles(t *testing.T) {
	directory := t.TempDir()
	configDir := t.TempDir()
	cfg := config.DefaultConfig()
	protocol := cfg.Server.Logs.Protocol["tor"]
	stream := protocol["daemon"]
	stream.Filename = "tor-custom.log"
	protocol["daemon"] = stream
	cfg.Server.Logs.Protocol["tor"] = protocol
	manager, err := configureLogging(directory, cfg, RunConfig{}, configDir)
	if err != nil {
		t.Fatal(err)
	}
	logging.Record("protocol.tor.daemon", []byte("Tor bootstrap completed"))
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "tor-custom.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(contents); got != "Tor bootstrap completed\n" {
		t.Fatalf("configured Tor protocol log = %q", got)
	}
}

func TestResolvePIDFilePathPrecedence(t *testing.T) {
	tests := []struct {
		name, flagValue, envValue, defaultValue, want string
	}{
		{name: "flag wins", flagValue: "/run/cli.pid", envValue: "/run/env.pid", defaultValue: "/run/default.pid", want: "/run/cli.pid"},
		{name: "environment wins over default", envValue: "/run/env.pid", defaultValue: "/run/default.pid", want: "/run/env.pid"},
		{name: "default used when unset", defaultValue: "/run/default.pid", want: "/run/default.pid"},
		{name: "whitespace falls through", flagValue: " ", envValue: " ", defaultValue: "/run/default.pid", want: "/run/default.pid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolvePIDFilePath(test.flagValue, test.envValue, test.defaultValue); got != test.want {
				t.Fatalf("ResolvePIDFilePath() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolveDirectoryPathPrecedence(t *testing.T) {
	tests := []struct {
		name, flagValue, environmentValue, configValue, defaultValue, want string
	}{
		{name: "flag wins", flagValue: "/logs/flag", environmentValue: "/logs/env", configValue: "/logs/file", defaultValue: "/logs/default", want: "/logs/flag"},
		{name: "environment wins", environmentValue: "/logs/env", configValue: "/logs/file", defaultValue: "/logs/default", want: "/logs/env"},
		{name: "file wins", configValue: "/logs/file", defaultValue: "/logs/default", want: "/logs/file"},
		{name: "default used when unset", defaultValue: "/logs/default", want: "/logs/default"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ResolveDirectoryPath(test.flagValue, test.environmentValue, test.configValue, test.defaultValue)
			if got != test.want {
				t.Fatalf("ResolveDirectoryPath() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestLogCreatedDirectoriesAtInfo(t *testing.T) {
	var messages []string
	logCreatedDirectories([]string{"/config/zipcodes", "/data/zipcodes"}, func(format string, values ...any) {
		messages = append(messages, fmt.Sprintf(format, values...))
	})
	want := []string{
		"INFO created directory: /config/zipcodes",
		"INFO created directory: /data/zipcodes",
	}
	if !reflect.DeepEqual(messages, want) {
		t.Fatalf("creation logs = %#v, want %#v", messages, want)
	}
}

func TestAbsoluteBackupDirectoryRetainsConfiguredPathOnResolutionFailure(t *testing.T) {
	configuredPath := "relative/backups"
	resolutionErr := errors.New("working directory unavailable")
	resolved, err := absoluteBackupDirectory(configuredPath, func(string) (string, error) {
		return "", resolutionErr
	})
	if resolved != configuredPath || !errors.Is(err, resolutionErr) {
		t.Fatalf("backup path resolution = (%q, %v), want configured path and wrapped error", resolved, err)
	}
}

func TestAbsoluteBackupDirectoryUsesResolvedPath(t *testing.T) {
	resolved, err := absoluteBackupDirectory("/var/lib/zipcodes/backups", func(path string) (string, error) {
		return "/var/lib/zipcodes/backups", nil
	})
	if err != nil || resolved != "/var/lib/zipcodes/backups" {
		t.Fatalf("backup path resolution = (%q, %v)", resolved, err)
	}
}

func TestResolveRuntimeAppPathResolvesSymlinkTargets(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "external", "data")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "data")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	var output bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	resolved, err := resolveRuntimeAppPath(link)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != target {
		t.Fatalf("resolved path = %q, want %q", resolved, target)
	}
	if !strings.Contains(output.String(), "INFO: resolved app path "+link+" -> "+target) {
		t.Fatalf("resolution was not logged: %q", output.String())
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("operator path was replaced: info=%v err=%v", info, err)
	}
}

func TestResolveRuntimeAppPathRejectsSymlinkLoop(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	if err := os.Symlink(second, first); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveRuntimeAppPath(first); err == nil {
		t.Fatal("symlink loop resolved without an error")
	}
}

func TestResolveRuntimeAppDirectoryChecksTargetTypeAndAllowsMissingTarget(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(filePath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveRuntimeAppDirectory(filePath); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("regular-file directory path error = %v, want a wrong-type error", err)
	}

	missingPath := filepath.Join(root, "missing")
	resolved, err := resolveRuntimeAppDirectory(missingPath)
	if err != nil || resolved != missingPath {
		t.Fatalf("missing directory target = (%q, %v), want %q and nil", resolved, err, missingPath)
	}

	target := filepath.Join(root, "external", "logs")
	link := filepath.Join(root, "logs")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err = resolveRuntimeAppDirectory(link)
	if err != nil || resolved != target {
		t.Fatalf("dangling directory link = (%q, %v), want target %q and nil", resolved, err, target)
	}
}

func TestRuntimePGPSecurityDirectoryStaysPinnedAfterSymlinkRetarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	link := filepath.Join(configDir, "security")
	firstTarget := filepath.Join(root, "first-security")
	secondTarget := filepath.Join(root, "second-security")
	for _, directory := range []string{configDir, firstTarget, secondTarget} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	firstPublicKey := []byte("first startup key")
	if err := os.WriteFile(filepath.Join(firstTarget, "pgp.pub.asc"), firstPublicKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondTarget, "pgp.pub.asc"), []byte("retargeted key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstTarget, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err := resolveProjectPGPSecurityDir(configDir)
	if err != nil || resolved != firstTarget {
		t.Fatalf("resolved PGP security directory = (%q, %v), want %q", resolved, err, firstTarget)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, link); err != nil {
		t.Fatal(err)
	}
	if key := readResolvedProjectPGPPublicKey(resolved); !bytes.Equal(key, firstPublicKey) {
		t.Fatalf("contact PGP public key followed the retargeted security directory: got %q, want startup target key %q", key, firstPublicKey)
	}
	release, err := lockResolvedProjectPGP(resolved)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := os.Stat(filepath.Join(firstTarget, ".pgp.lock")); err != nil {
		t.Fatalf("PGP lock did not stay on the startup-resolved target: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secondTarget, ".pgp.lock")); !os.IsNotExist(err) {
		t.Fatalf("PGP lock followed the retargeted directory link: err=%v", err)
	}
}

func TestSecurityCleanupTaskUsesPinnedPGPSecurityDirectoryAfterSymlinkRetarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	link := filepath.Join(configDir, "security")
	firstTarget := filepath.Join(root, "first-security")
	secondTarget := filepath.Join(root, "second-security")
	for _, directory := range []string{configDir, firstTarget, secondTarget} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	for _, directory := range []string{firstTarget, secondTarget} {
		path := filepath.Join(directory, "pgp.priv.old.asc.enc")
		if err := os.WriteFile(path, []byte("encrypted retired key"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := now.Add(-31 * 24 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(firstTarget, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err := resolveProjectPGPSecurityDir(configDir)
	if err != nil || resolved != firstTarget {
		t.Fatalf("resolved PGP security directory = (%q, %v), want %q", resolved, err, firstTarget)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, link); err != nil {
		t.Fatal(err)
	}

	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	taskScheduler := scheduler.New()
	registerSecurityCleanupTask(taskScheduler, db, config.DefaultConfig(), resolved)
	if err := taskScheduler.RunNow("security_cleanup"); err != nil {
		t.Fatalf("run security cleanup on pinned target: %v", err)
	}
	if _, err := os.Stat(filepath.Join(firstTarget, "pgp.priv.old.asc.enc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired key on startup target remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secondTarget, "pgp.priv.old.asc.enc")); err != nil {
		t.Fatalf("cleanup followed retargeted link: %v", err)
	}
}

func TestEnsureOptionalRuntimeDirectoryDegradesOnFailure(t *testing.T) {
	root := t.TempDir()
	parentFile := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(parentFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	logf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}
	if ensureOptionalRuntimeDirectory(filepath.Join(parentFile, "cache"), "cache", nil, logf) {
		t.Fatal("unavailable optional directory was marked ready")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "optional cache directory") {
		t.Fatalf("warnings = %v, want one optional-cache warning", warnings)
	}

	readyPath := filepath.Join(root, "logs")
	if !ensureOptionalRuntimeDirectory(readyPath, "log", nil, logf) {
		t.Fatal("usable optional log directory was marked unavailable")
	}
	if info, err := os.Stat(readyPath); err != nil || !info.IsDir() {
		t.Fatalf("optional log directory = (%v, %v), want created directory", info, err)
	}
}

func TestResolveMaintenanceAppDirectoriesUsesSymlinkTargets(t *testing.T) {
	root := t.TempDir()
	configTarget := filepath.Join(root, "external", "config")
	dataTarget := filepath.Join(root, "external", "data")
	if err := os.MkdirAll(configTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	configLink := filepath.Join(root, "config")
	dataLink := filepath.Join(root, "data")
	if err := os.Symlink(configTarget, configLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(dataTarget, dataLink); err != nil {
		t.Fatal(err)
	}

	gotConfig, gotData, err := resolveMaintenanceAppDirectories(configLink, dataLink)
	if err != nil {
		t.Fatalf("resolve maintenance directories: %v", err)
	}
	if gotConfig != configTarget || gotData != dataTarget {
		t.Fatalf("resolved maintenance directories = (%q, %q), want (%q, %q)", gotConfig, gotData, configTarget, dataTarget)
	}
	for _, link := range []string{configLink, dataLink} {
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("maintenance path %s was changed: info=%v err=%v", link, info, err)
		}
	}
}

func TestLoadMaintenanceConfigPreservesServerFileSymlink(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	targetDir := filepath.Join(root, "external")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(targetDir, "server.yml")
	writeCurrentConfigFixture(t, target, "server:\n  port: \"64755\"\n")
	link := filepath.Join(configDir, "server.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg, err := loadMaintenanceConfig(configDir)
	if err != nil {
		t.Fatalf("load symlinked maintenance config: %v", err)
	}
	if cfg.Server.Port != "64755" {
		t.Fatalf("loaded linked server.port = %q, want 64755", cfg.Server.Port)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("server.yml link was replaced: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("server.yml target disappeared: %v", err)
	}
}

func TestResolveRuntimeSQLiteURLCanRecoverAfterPathRepair(t *testing.T) {
	root := t.TempDir()
	blockedParent := filepath.Join(root, "blocked")
	if err := os.WriteFile(blockedParent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(blockedParent, "server.db")
	if _, _, err := resolveRuntimeSQLiteURL(databasePath); err == nil {
		t.Fatal("resolveRuntimeSQLiteURL() succeeded with a regular-file parent")
	}
	if err := os.Remove(blockedParent); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blockedParent, 0o700); err != nil {
		t.Fatal(err)
	}
	gotURL, gotPath, err := resolveRuntimeSQLiteURL(databasePath)
	if err != nil {
		t.Fatalf("resolveRuntimeSQLiteURL() after path repair: %v", err)
	}
	wantPath, err := filepath.Abs(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != wantPath || gotPath != wantPath {
		t.Fatalf("resolved URL/path = %q/%q, want %q", gotURL, gotPath, wantPath)
	}
}

func TestPendingInstalledUpdateIsAuditedBeforeNotification(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{
		Files: map[string]logging.FileConfig{"audit": {Enabled: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close logging manager: %v", err)
		}
	})
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	installer := updatepkg.Installer{DataDir: t.TempDir(), CurrentVersion: "2.0.0"}
	if err := os.WriteFile(filepath.Join(installer.DataDir, "update-installed-event"), []byte("1.0.0\n2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var delivered updatepkg.Event
	updatepkg.SetEventHook(func(event updatepkg.Event) { delivered = event })
	t.Cleanup(func() { updatepkg.SetEventHook(nil) })
	for range 2 {
		if err := deliverPendingInstalledUpdate(context.Background(), db, installer); err != nil {
			t.Fatal(err)
		}
	}
	if delivered.Name != "update_installed" || delivered.PreviousVersion != "1.0.0" || delivered.Version != "2.0.0" {
		t.Fatalf("installed update notification = %+v", delivered)
	}
	auditData, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if count := bytes.Count(auditData, []byte(`"event":"update.installed"`)); count != 1 {
		t.Fatalf("installed audit event count = %d, want 1: %s", count, auditData)
	}
}

func TestPendingWindowsUpdateFailureIsAuditedBeforeNotification(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{
		Files: map[string]logging.FileConfig{"audit": {Enabled: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close logging manager: %v", err)
		}
	})
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "update"), 0o700); err != nil {
		t.Fatal(err)
	}
	installer := updatepkg.Installer{DataDir: dataDir}
	if err := installer.WriteWindowsHelperFailure(updatepkg.WindowsHelperFailure{Version: "2.0.0", FailureStage: "replacement", Reason: "service start failed"}); err != nil {
		t.Fatal(err)
	}
	var delivered updatepkg.Event
	updatepkg.SetEventHook(func(event updatepkg.Event) { delivered = event })
	t.Cleanup(func() { updatepkg.SetEventHook(nil) })
	for range 2 {
		if err := deliverPendingWindowsUpdateFailure(context.Background(), db, installer, &config.ServerConfig{}); err != nil {
			t.Fatal(err)
		}
	}
	if delivered.Name != "update_failed" || delivered.Version != "2.0.0" || delivered.FailureStage != "replacement" {
		t.Fatalf("update failure notification = %+v", delivered)
	}
	auditData, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if count := bytes.Count(auditData, []byte(`"event":"update.failed"`)); count != 1 {
		t.Fatalf("update failure audit event count = %d, want 1: %s", count, auditData)
	}
}

func TestPendingWindowsUpdateFailureRemainsWhenAuditSinkIsUnavailable(t *testing.T) {
	manager := logging.ConfigureConsole(logging.Config{})
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close logging manager: %v", err)
		}
	})
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "update"), 0o700); err != nil {
		t.Fatal(err)
	}
	installer := updatepkg.Installer{DataDir: dataDir}
	if err := installer.WriteWindowsHelperFailure(updatepkg.WindowsHelperFailure{Version: "2.0.0", FailureStage: "replacement", Reason: "service start failed"}); err != nil {
		t.Fatal(err)
	}
	if err := deliverPendingWindowsUpdateFailure(context.Background(), db, installer, &config.ServerConfig{}); !errors.Is(err, logging.ErrAuditUnavailable) {
		t.Fatalf("deliver without audit sink = %v, want ErrAuditUnavailable", err)
	}
	if _, found, err := installer.PendingWindowsHelperFailure(); err != nil || !found {
		t.Fatalf("failure marker after audit error = found %v, err %v", found, err)
	}
}

func TestStartupUpdateIsAppliedBeforePendingNotification(t *testing.T) {
	t.Run("applied update restarts before notification", func(t *testing.T) {
		var calls []string
		applied, applyErr, postErr := processStartupUpdate(true,
			func() (bool, error) { calls = append(calls, "apply"); return true, nil },
			func() error { calls = append(calls, "restart"); return nil },
			func() error { calls = append(calls, "notify"); return nil },
		)
		if !applied || applyErr != nil || postErr != nil {
			t.Fatalf("startup update result = (%t, %v, %v)", applied, applyErr, postErr)
		}
		if !reflect.DeepEqual(calls, []string{"apply", "restart"}) {
			t.Fatalf("startup update call order = %v", calls)
		}
	})

	t.Run("no staged update emits pending notification after check", func(t *testing.T) {
		var calls []string
		applied, applyErr, postErr := processStartupUpdate(true,
			func() (bool, error) { calls = append(calls, "apply"); return false, nil },
			func() error { calls = append(calls, "restart"); return nil },
			func() error { calls = append(calls, "notify"); return nil },
		)
		if applied || applyErr != nil || postErr != nil {
			t.Fatalf("startup update result = (%t, %v, %v)", applied, applyErr, postErr)
		}
		if !reflect.DeepEqual(calls, []string{"apply", "notify"}) {
			t.Fatalf("startup update call order = %v", calls)
		}
	})

	t.Run("non-root startup skips staged-update check", func(t *testing.T) {
		var calls []string
		applied, applyErr, postErr := processStartupUpdate(false, nil, nil,
			func() error { calls = append(calls, "notify"); return nil },
		)
		if applied || applyErr != nil || postErr != nil {
			t.Fatalf("startup update result = (%t, %v, %v)", applied, applyErr, postErr)
		}
		if !reflect.DeepEqual(calls, []string{"notify"}) {
			t.Fatalf("startup update call order = %v", calls)
		}
	})
}

func TestWritePIDFileFailureWarnsAndAllowsStartup(t *testing.T) {
	path := "/run/apimgr/zipcodes/zipcodes.pid"
	writeErr := errors.New("permission denied")
	var warnings []string
	write := func(gotPath string, systemMode bool) error {
		if gotPath != path || !systemMode {
			t.Fatalf("PID write arguments = (%q, %t)", gotPath, systemMode)
		}
		return writeErr
	}
	warn := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}

	if acquired, err := writePIDFileOrWarn(path, true, write, warn); acquired || err != nil {
		t.Fatal("failed PID-file write reported as acquired")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], path) || !strings.Contains(warnings[0], writeErr.Error()) {
		t.Fatalf("PID-file warnings = %v", warnings)
	}
}

func TestWritePIDFileSuccessDoesNotWarn(t *testing.T) {
	warned := false
	write := func(string, bool) error { return nil }
	warn := func(string, ...any) { warned = true }
	if acquired, err := writePIDFileOrWarn("server.pid", false, write, warn); !acquired || err != nil {
		t.Fatal("successful PID-file write was not reported as acquired")
	}
	if warned {
		t.Fatal("successful PID-file write emitted a warning")
	}
}

func TestWritePIDFileAlreadyRunningRemainsFatal(t *testing.T) {
	var warnings int
	write := func(string, bool) error {
		return fmt.Errorf("%w (pid %d)", paths.ErrAlreadyRunning, 42)
	}
	warn := func(string, ...any) { warnings++ }
	acquired, err := writePIDFileOrWarn("server.pid", false, write, warn)
	if acquired || !errors.Is(err, paths.ErrAlreadyRunning) || warnings != 0 {
		t.Fatalf("already-running result = (acquired=%t, err=%v, warnings=%d)", acquired, err, warnings)
	}
}

func TestCleanupBackupWriteProbeReportsCloseAndRemoveFailures(t *testing.T) {
	closeErr := errors.New("close failed")
	removeErr := errors.New("remove failed")
	var warnings []string
	removed := ""
	cleanupBackupWriteProbe("/backups/.zipcodes-write-probe-1", func() error {
		return closeErr
	}, func(name string) error {
		removed = name
		return removeErr
	}, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	if removed != "/backups/.zipcodes-write-probe-1" {
		t.Fatalf("probe removal path = %q", removed)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], closeErr.Error()) || !strings.Contains(warnings[1], removeErr.Error()) {
		t.Fatalf("cleanup warnings = %v", warnings)
	}
}

func TestPrivateStartupDirectoryFailuresWarnAndContinue(t *testing.T) {
	directories := []string{"/data/assets", "/config/ssl", "/data/security"}
	createErr := errors.New("permission denied")
	var created []string
	var warnings []string
	createPrivateStartupDirectories(directories, func(path string, mode os.FileMode) error {
		created = append(created, path)
		if mode != 0o700 {
			t.Fatalf("directory mode = %04o, want 0700", mode)
		}
		if path == directories[1] {
			return createErr
		}
		return nil
	}, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	if !reflect.DeepEqual(created, directories) {
		t.Fatalf("directory creation attempts = %v, want %v", created, directories)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], filepath.Base(directories[1])) || !strings.Contains(warnings[0], createErr.Error()) {
		t.Fatalf("directory warnings = %v, want one warning for failed optional directory", warnings)
	}
}

func TestStartupMaintenanceTLSAllowsFirstHandshakeIssuance(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "zipcodes.example"
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Challenge = "http-01"

	tlsConfig, err := startupMaintenanceTLS(cfg, t.TempDir(), "80,443")
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig == nil || tlsConfig.GetCertificate == nil {
		t.Fatalf("startup TLS config = %+v, want a certificate selector for first-handshake issuance", tlsConfig)
	}
}

func TestStartupMaintenanceTLSRejectsHTTPSOnlyWithoutCertificate(t *testing.T) {
	t.Setenv("DOMAIN", "zipcodes.example")
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "zipcodes.example"
	tlsConfig, err := startupMaintenanceTLS(cfg, t.TempDir(), "443")
	if err == nil || tlsConfig != nil {
		t.Fatalf("HTTPS-only maintenance TLS = (%v, %v), want unavailable certificate error", tlsConfig, err)
	}
	if !strings.Contains(err.Error(), "/etc/letsencrypt/live/domain/fullchain.pem") || !strings.Contains(err.Error(), filepath.Join("ssl", "local", "zipcodes.example", "fullchain.pem")) {
		t.Fatalf("certificate error does not name checked paths: %v", err)
	}
}

func TestRuntimeTLSFailuresDisableTLSInsteadOfStoppingStartup(t *testing.T) {
	t.Run("missing hostname disables SSL and issuance", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Server.SSL.Enabled = true
		cfg.Server.SSL.LetsEncrypt.Enabled = true
		manager, tlsConfig, unavailable := prepareRuntimeTLS(cfg, t.TempDir(), nil, nil, true)
		if manager == nil || tlsConfig != nil || !unavailable || cfg.Server.SSL.Enabled || cfg.Server.SSL.LetsEncrypt.Enabled {
			t.Fatalf("missing-hostname TLS state: manager=%v tls=%v ssl=%t letsencrypt=%t", manager != nil, tlsConfig != nil, cfg.Server.SSL.Enabled, cfg.Server.SSL.LetsEncrypt.Enabled)
		}
	})
	t.Run("missing certificate disables SSL", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Server.FQDN = "zipcodes.example"
		cfg.Server.SSL.Enabled = true
		manager, tlsConfig, unavailable := prepareRuntimeTLS(cfg, t.TempDir(), nil, []string{cfg.Server.FQDN}, true)
		if manager == nil || tlsConfig != nil || !unavailable || cfg.Server.SSL.Enabled {
			t.Fatalf("missing-certificate TLS state: manager=%v tls=%v ssl=%t", manager != nil, tlsConfig != nil, cfg.Server.SSL.Enabled)
		}
	})
	t.Run("HTTPS-only port is not downgraded when SSL is otherwise disabled", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Server.FQDN = "zipcodes.example"
		manager, tlsConfig, unavailable := prepareRuntimeTLS(cfg, t.TempDir(), nil, []string{cfg.Server.FQDN}, true)
		if manager == nil || tlsConfig != nil || !unavailable || cfg.Server.SSL.Enabled {
			t.Fatalf("port-443 TLS state: manager=%v tls=%v unavailable=%t ssl=%t", manager != nil, tlsConfig != nil, unavailable, cfg.Server.SSL.Enabled)
		}
	})
}

func TestTLSListenerConfiguredUsesConfiguredProtocol(t *testing.T) {
	tests := []struct {
		name  string
		ports string
		ssl   bool
		index int
		want  bool
	}{
		{name: "single 443 is HTTPS", ports: "443", want: true},
		{name: "single HTTP remains HTTP", ports: "8080", want: false},
		{name: "SSL overrides a single HTTP port", ports: "8080", ssl: true, want: true},
		{name: "dual first port is HTTP", ports: "80,443", ssl: true, index: 0, want: false},
		{name: "dual second port is HTTPS when SSL is enabled", ports: "80,443", ssl: true, index: 1, want: true},
		{name: "dual second port is HTTPS when SSL is disabled", ports: "80,443", index: 1, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Server.SSL.Enabled = test.ssl
			if got := tlsListenerConfigured(cfg, test.ports, test.index); got != test.want {
				t.Fatalf("tlsListenerConfigured(%q, %d) = %t, want %t", test.ports, test.index, got, test.want)
			}
		})
	}
	if tlsListenerUsable(true, nil) {
		t.Fatal("HTTPS listener without TLS configuration was considered usable")
	}
	if !tlsListenerUsable(false, nil) {
		t.Fatal("HTTP listener was rejected because TLS configuration is unavailable")
	}
}

func TestSSLManagerReloadAppliesACMESettingsWithoutChangingTLSListeners(t *testing.T) {
	previous := config.DefaultConfig()
	previous.Server.SSL.Enabled = true
	previous.Server.SSL.Cert = "old.crt"
	previous.Server.SSL.Key = "old.key"
	previous.Server.SSL.MinVersion = "1.2"
	previous.Server.SSL.LetsEncrypt.Enabled = true
	previous.Server.SSL.LetsEncrypt.Email = "old@example.test"
	previous.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"TOKEN": "old"}
	next := config.DefaultConfig()
	next.Server.SSL.Enabled = false
	next.Server.SSL.Cert = "new.crt"
	next.Server.SSL.Key = "new.key"
	next.Server.SSL.MinVersion = "1.3"
	next.Server.SSL.LetsEncrypt.Enabled = true
	next.Server.SSL.LetsEncrypt.Email = "new@example.test"
	next.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	next.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"TOKEN": "new"}
	next.Secrets.Server.Security.EncryptionKey = strings.Repeat("a", 64)

	if !sslManagerReloadRequired(previous, next) {
		t.Fatal("ACME settings and encryption-key changes did not request a manager reload")
	}
	got := sslManagerConfigForReload(previous, next, t.TempDir(), nil)
	if !got.Enabled || got.Cert != filepath.Join(got.CertPath, "old.crt") || got.Key != filepath.Join(got.CertPath, "old.key") || got.MinVersion != "1.2" {
		t.Fatalf("reload changed restart-required TLS listener settings: %+v", got)
	}
	if !got.LetsEncrypt.Enabled || got.LetsEncrypt.Email != "new@example.test" || got.LetsEncrypt.Challenge != "dns-01" || got.LetsEncrypt.DNSCredentials["TOKEN"] != "new" || len(got.LetsEncrypt.EncryptionKey) != 32 {
		t.Fatalf("reload did not apply the new ACME settings: %+v", got.LetsEncrypt)
	}
}

func TestSSLRenewalReloadTracksScheduleSettings(t *testing.T) {
	previous := config.DefaultConfig()
	next := config.DefaultConfig()
	if sslRenewalReloadRequired(previous, next) {
		t.Fatal("unchanged scheduler settings requested SSL renewal reload")
	}
	next.Server.Scheduler.Tasks["ssl_renewal"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "@every 10h"}
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("SSL renewal schedule change did not request reload")
	}
	next = config.DefaultConfig()
	next.Server.Scheduler.Timezone = "UTC"
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("scheduler timezone change did not request SSL renewal reload")
	}
	next = config.DefaultConfig()
	next.Server.Scheduler.CatchUpWindow = "2h"
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("scheduler catch-up window change did not request SSL renewal reload")
	}
	next = config.DefaultConfig()
	next.Server.SSL.LetsEncrypt.Domains = []string{"api.example.test", "www.example.test"}
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("certificate domain change did not request SSL renewal reload")
	}
}

func TestSchedulerTaskReloadTracksTimezoneAndTaskSettings(t *testing.T) {
	previous := config.DefaultConfig()
	next := config.DefaultConfig()
	for _, taskName := range []string{"keyserver_retry", "update_check", "public_ip_refresh"} {
		if schedulerTaskReloadRequired(previous, next, taskName) {
			t.Fatalf("unchanged %s settings requested a reload", taskName)
		}
		t.Run(taskName, func(t *testing.T) {
			next.Server.Scheduler.Timezone = "UTC"
			if !schedulerTaskReloadRequired(previous, next, taskName) {
				t.Fatal("timezone change did not request a task reload")
			}
			next = config.DefaultConfig()
			task := next.Server.Scheduler.Tasks[taskName]
			task.Schedule = "@every 7h"
			next.Server.Scheduler.Tasks[taskName] = task
			if !schedulerTaskReloadRequired(previous, next, taskName) {
				t.Fatal("task schedule change did not request a reload")
			}
			next = config.DefaultConfig()
		})
	}
}

func TestSchedulerStartupLogsOneSortedTaskSummary(t *testing.T) {
	tasks := scheduler.New()
	tasks.AddTask("zeta", time.Hour, func() error { return nil })
	tasks.AddTask("alpha", time.Hour, func() error { return nil })

	previousOutput := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	var output bytes.Buffer
	log.SetOutput(&output)
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	logSchedulerStartup(tasks)
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("startup log lines = %q, want exactly one", output.String())
	}
	if !strings.HasSuffix(lines[0], "INFO Scheduler: registered tasks: alpha, zeta") {
		t.Fatalf("startup summary = %q", lines[0])
	}
}

func TestSSLExpiryNoticeDaysFollowConfiguredEmailThresholds(t *testing.T) {
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		days  int
		warn  bool
		email bool
	}{
		{days: 30, warn: true},
		{days: 14, warn: true},
		{days: 7, warn: true, email: true},
		{days: 3, warn: true, email: true},
		{days: 1, warn: true, email: true},
		{days: 2},
		{days: 0},
	} {
		t.Run(fmt.Sprintf("%d days", test.days), func(t *testing.T) {
			days, warn, email := sslExpiryNoticeDays(now.Add(time.Duration(test.days)*24*time.Hour), now)
			if test.days == 0 {
				if warn || email {
					t.Fatalf("expired certificate notice = days %d, warn %t, email %t", days, warn, email)
				}
				return
			}
			if days != test.days || warn != test.warn || email != test.email {
				t.Fatalf("SSL expiry notice = days %d, warn %t, email %t; want days %d, warn %t, email %t", days, warn, email, test.days, test.warn, test.email)
			}
		})
	}
}

func TestRegisterSSLRenewalTaskCanResetPersistedNextRun(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	staleNextRun := time.Now().Add(30 * 24 * time.Hour)
	if err := db.SaveScheduledTaskWithSchedule("ssl_renewal", "@every 10h", staleNextRun, true); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["ssl_renewal"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "@every 10h"}
	registerSSLRenewalTaskWithReset(scheduler.New(), nil, nil, cfg, db, true)
	state, exists, err := db.GetScheduledTask("ssl_renewal")
	if err != nil || !exists || !state.NextRun.Before(staleNextRun) || !state.NextRun.After(time.Now()) {
		t.Fatalf("reset SSL renewal next run = %v, exists=%t, err=%v; want recomputed future time", state.NextRun, exists, err)
	}
}

func TestRuntimeDatabaseDriverUsesURLSchemeAndDefaults(t *testing.T) {
	for _, test := range []struct {
		name, configured, databaseURL, want string
	}{
		{name: "PostgreSQL configured driver is retained", configured: "postgres", want: "postgres"},
		{name: "invalid configured driver defaults", configured: "unsupported-driver", want: "sqlite"},
		{name: "remote URL selects libsql", configured: "sqlite", databaseURL: "libsql://db.example.test", want: "libsql"},
		{name: "file URL selects sqlite", configured: "libsql", databaseURL: "file:/var/lib/zipcodes/server.db", want: "sqlite"},
		{name: "PostgreSQL URL selects postgres", configured: "sqlite", databaseURL: "postgres://db.example.test/zipcodes", want: "postgres"},
		{name: "MySQL URL selects mysql", configured: "sqlite", databaseURL: "mysql://db.example.test/zipcodes", want: "mysql"},
		{name: "MariaDB URL selects mysql", configured: "sqlite", databaseURL: "mariadb://db.example.test/zipcodes", want: "mysql"},
		{name: "SQL Server URL selects sqlserver", configured: "sqlite", databaseURL: "sqlserver://db.example.test/zipcodes", want: "sqlserver"},
		{name: "unknown URL scheme is not replaced", configured: "sqlite", databaseURL: "oracle://db.example.test/zipcodes", want: "sqlite"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := resolveRuntimeDatabaseDriver(test.configured, test.databaseURL); got != test.want {
				t.Fatalf("runtime database driver = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRegisterLogRotationTaskUsesUTCAndCannotBeDisabled(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	manager, err := logging.Configure(t.TempDir(), logging.Config{Files: map[string]logging.FileConfig{
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	scheduled := scheduler.New()
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Timezone = "America/Los_Angeles"
	cfg.Server.Scheduler.Tasks["log_rotation"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "0 0 * * *"}
	RegisterLogRotationTask(scheduled, db, cfg, manager)
	tasks := scheduled.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "log_rotation" || tasks[0].Interval != 24*time.Hour || !tasks[0].Enabled {
		t.Fatalf("log rotation task registration = %+v", tasks)
	}
	if tasks[0].NextRun.Location() != time.UTC || tasks[0].NextRun.Hour() != 0 || tasks[0].NextRun.Minute() != 0 {
		t.Fatalf("log rotation task next run = %s, want midnight UTC independent of scheduler.timezone", tasks[0].NextRun)
	}
}

func TestRegisterDatabaseCheckTaskPersistsSuccessfulProbe(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["database_check"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "@every 1m"}
	scheduled := scheduler.New()
	RegisterDatabaseCheckTask(scheduled, db, cfg, nil)
	if err := scheduled.RunNow("database_check"); err != nil {
		t.Fatal(err)
	}
	state, exists, err := db.GetScheduledTask("database_check")
	if err != nil || !exists || state.Schedule != "@every 1m" {
		t.Fatalf("database check state = %#v, exists=%t, err=%v", state, exists, err)
	}
	if state.LastStatus != "success" || state.RunCount != 1 {
		t.Fatalf("database check outcome = %q, %d", state.LastStatus, state.RunCount)
	}
}

func TestRegisterCookieKeyRotationTaskPersistsConfiguredMandatorySchedule(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["cookie_key_rotation"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "15 4 * * *"}
	scheduled := scheduler.New()
	RegisterCookieKeyRotationTask(scheduled, db, cfg)
	tasks := scheduled.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "cookie_key_rotation" || !tasks[0].Enabled {
		t.Fatalf("cookie key rotation registration = %+v", tasks)
	}
	state, exists, err := db.GetScheduledTask("cookie_key_rotation")
	if err != nil || !exists || state.Schedule != "15 4 * * *" || !state.Enabled {
		t.Fatalf("cookie key rotation state = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestRegisterHealthcheckSelfTaskRecordsFailure(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	scheduled := scheduler.New()
	wantErr := errors.New("unhealthy")
	RegisterHealthcheckSelfTask(scheduled, db, cfg, func(context.Context) error { return wantErr })
	if err := scheduled.RunNow("healthcheck_self"); !errors.Is(err, wantErr) {
		t.Fatalf("self-health run error = %v, want %v", err, wantErr)
	}
	state, exists, err := db.GetScheduledTask("healthcheck_self")
	if err != nil || !exists || state.LastStatus != "failed" || state.LastError != wantErr.Error() || state.FailCount != 1 {
		t.Fatalf("self-health failure state = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestRegisterHealthProbeTaskPersistsAndRefreshesCachedChecks(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	scheduled := scheduler.New()
	refreshes := 0
	RegisterHealthProbeTask(scheduled, db, cfg, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		refreshes++
		return nil
	})
	if err := scheduled.RunNow("health_probe"); err != nil {
		t.Fatalf("health probe run: %v", err)
	}
	state, exists, err := db.GetScheduledTask("health_probe")
	if err != nil || !exists || state.Schedule != "@every 30s" || state.LastStatus != "success" || refreshes != 1 {
		t.Fatalf("health probe state = %#v, exists=%t, refreshes=%d, err=%v", state, exists, refreshes, err)
	}
}
