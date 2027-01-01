package app

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/backup"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/svcmgr"
)

func TestBackupLimitsValidateEveryConfiguredSize(t *testing.T) {
	limits, err := backupLimits(config.DefaultConfig().Server.Restore)
	if err != nil || limits.MaxArchiveSize != 20<<30 || limits.MaxExpandedSize != 50<<30 || limits.MaxFiles != 1000000 || limits.MaxPathLength != 4096 {
		t.Fatalf("default backup limits = %+v, %v", limits, err)
	}
	for _, field := range []string{"max_archive_size", "max_expanded_size"} {
		restore := config.DefaultConfig().Server.Restore
		switch field {
		case "max_archive_size":
			restore.MaxArchiveSize = "invalid"
		case "max_expanded_size":
			restore.MaxExpandedSize = "invalid"
		}
		if _, err := backupLimits(restore); err == nil {
			t.Errorf("invalid %s was accepted", field)
		}
	}
}

func TestBackupArgumentErrorsUseSelectedLanguage(t *testing.T) {
	for _, test := range []struct {
		name    string
		command string
		args    []string
		want    string
	}{
		{name: "too many backup names", command: "backup", args: []string{"one.tar.gz", "two.tar.gz"}, want: "La copia de seguridad acepta como máximo un nombre de archivo."},
		{name: "relative directory", command: "backup", args: []string{"nested/file.tar.gz"}, want: "La ruta de una copia relativa no puede incluir un directorio."},
		{name: "too many restore names", command: "restore", args: []string{"one.tar.gz", "two.tar.gz"}, want: "La restauración acepta como máximo un nombre de archivo."},
		{name: "unknown command", command: "snapshot", want: "Comando de mantenimiento de copias desconocido: snapshot."},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateBackupArguments(test.command, test.args, "es"); err == nil || err.Error() != test.want {
				t.Fatalf("Spanish backup validation error = %v; want %q", err, test.want)
			}
		})
	}
}

func TestRestoreStartGuidanceIsOnlyShownForNewServer(t *testing.T) {
	if got := restoreStartGuidance("es", false); got != "" {
		t.Fatalf("existing-server restore guidance = %q, want no extra guidance", got)
	}
	command, supported := svcmgr.SuggestedStartCommand()
	got := restoreStartGuidance("es", true)
	if supported {
		want := i18n.T("es", "cli.backup_restore_start_command", map[string]any{"command": command})
		if got != want || !strings.Contains(got, command) {
			t.Fatalf("new-server restore guidance = %q, want %q", got, want)
		}
		return
	}
	want := i18n.T("es", "cli.backup_restore_no_service_manager", nil)
	if got != want {
		t.Fatalf("unsupported-manager restore guidance = %q, want %q", got, want)
	}
}

func TestBackupOperationFailuresUseSelectedLanguage(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config")
	if err := os.WriteFile(configPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := handleBackupMaintenance("backup", nil, configPath, filepath.Join(root, "data"), filepath.Join(root, "backups"), false, false, "es")
	if err == nil || !strings.HasPrefix(err.Error(), "La operación de copia de seguridad falló:") {
		t.Fatalf("Spanish backup operation error = %v", err)
	}
	var operationError backupOperationError
	if !errors.As(err, &operationError) || operationError.Unwrap() == nil {
		t.Fatalf("backup operation error does not preserve its cause: %v", err)
	}
}

func TestRemoteRestoreOnlyImportsAbsentApplicationSecrets(t *testing.T) {
	for _, test := range []struct {
		name              string
		remote            bool
		remoteWasEmpty    bool
		hasCurrentSecrets bool
		want              bool
	}{
		{name: "local restore replaces secrets", want: true},
		{name: "empty remote without secrets imports snapshot", remote: true, remoteWasEmpty: true, want: true},
		{name: "empty remote with generated secrets keeps its values", remote: true, remoteWasEmpty: true, hasCurrentSecrets: true, want: false},
		{name: "populated remote without app-secret rows stays untouched", remote: true, want: false},
		{name: "populated remote with secrets keeps its values", remote: true, hasCurrentSecrets: true, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldRestoreBackupAppSecrets(test.remote, test.remoteWasEmpty, test.hasCurrentSecrets); got != test.want {
				t.Fatalf("shouldRestoreBackupAppSecrets() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestOpenMaintenanceDatabaseUsesDatabaseDirectory(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Database.Driver = "sqlite"
	cfg.Server.Database.URL = ""
	databaseDir := t.TempDir()
	t.Setenv("DATABASE_DIR", databaseDir)
	db, resolvedPath, err := openMaintenanceDatabase(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if db.IsRemote() || resolvedPath != filepath.Join(databaseDir, "server.db") {
		t.Fatalf("DATABASE_DIR selected remote=%v path=%q", db.IsRemote(), resolvedPath)
	}
}

func TestManualBackupCreationAndVerification(t *testing.T) {
	configDir, dataDir, backupDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), "maintenance:\n  cleanup:\n    disk_threshold: 100\nbackup:\n  retention:\n    keep_weekly: 1\n    keep_monthly: 1\n    keep_yearly: 1\n")
	linksDir := t.TempDir()
	configLink, dataLink := filepath.Join(linksDir, "config"), filepath.Join(linksDir, "data")
	if err := os.Symlink(configDir, configLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(dataDir, dataLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	loaded, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Server.Maintenance.Cleanup.DiskThreshold != 100 {
		t.Fatalf("backup disk threshold = %d, want configured value 100", loaded.Server.Maintenance.Cleanup.DiskThreshold)
	}
	output := captureStdout(t, func() {
		if err := handleBackupMaintenance("backup", nil, configLink, dataLink, backupDir, false, false); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(output, "Backup verified:") {
		t.Fatalf("manual backup output = %q", output)
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("manual backup artifacts = %v, %v", entries, err)
	}
	archiveName := ""
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tar.gz") {
			archiveName = entry.Name()
		}
	}
	if archiveName == "" {
		t.Fatalf("manual backup archive is missing: %v", entries)
	}
	if err := handleBackupMaintenance("backup", []string{"test", archiveName}, configDir, dataDir, backupDir, false, false); err != nil {
		t.Fatalf("verify manual backup: %v", err)
	}
}

func TestManualBackupUsesFallbackAndPersistsPrimary(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	primary := filepath.Join(root, "primary")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), "maintenance:\n  cleanup:\n    disk_threshold: 100\n")
	if err := os.WriteFile(primary, []byte("primary is unavailable"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := handleBackupMaintenance("backup", nil, configDir, dataDir, primary, false, false); err != nil {
			t.Error(err)
		}
	})
	fallback := filepath.Join(dataDir, "backup")
	entries, err := os.ReadDir(fallback)
	if err != nil {
		t.Fatal(err)
	}
	foundArchive := false
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tar.gz") {
			foundArchive = true
		}
	}
	if !foundArchive || !strings.Contains(output, "Backup verified:") {
		t.Fatalf("fallback backup output=%q entries=%v", output, entries)
	}
	state, err := backup.ReadDirectoryState(dataDir)
	if err != nil || state.Primary != primary || !slices.Contains(state.WrittenDirs, fallback) {
		t.Fatalf("saved backup directory state = %+v, %v", state, err)
	}
	if _, err := os.Stat(filepath.Join(fallback, ".zipcodes-backup")); err != nil {
		t.Fatalf("fallback backup marker is missing: %v", err)
	}
}

func TestMaintenanceBackupUsesTopLevelBackupDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	configuredBackup := filepath.Join(root, "configured-backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := "maintenance:\n  cleanup:\n    disk_threshold: 100\nbackup:\n  dir: " + configuredBackup + "\n"
	writeCurrentConfigFixture(t, filepath.Join(configDir, "server.yml"), contents)
	t.Setenv("BACKUP_DIR", "")
	if err := handleBackupMaintenance("backup", nil, configDir, dataDir, "", false, false); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(configuredBackup)
	if err != nil {
		t.Fatal(err)
	}
	foundArchive := false
	for _, entry := range entries {
		foundArchive = foundArchive || strings.HasSuffix(entry.Name(), ".tar.gz")
	}
	if !foundArchive {
		t.Fatalf("configured backup directory has no archive: %v", entries)
	}
}

func TestBackupTestSelectsNewestFullAcrossPrimaryAndFallback(t *testing.T) {
	t.Setenv("ZIPCODES_BACKUP_PASSWORD", "")
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	primary := filepath.Join(root, "primary")
	fallback := filepath.Join(root, "data", "backup")
	for _, directory := range []string{configDir, primary, fallback} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		directory string
		filename  string
	}{{primary, "zipcodes_backup_2026-12-20.tar.gz"}, {fallback, "zipcodes_backup_2026-12-27.tar.gz"}} {
		if _, _, err := backup.Create(context.Background(), backup.Options{
			ProjectName: "zipcodes", BackupDir: item.directory, ConfigDir: configDir, Filename: item.filename,
		}); err != nil {
			t.Fatalf("create %s: %v", item.filename, err)
		}
	}
	var tested []string
	err := runBackupTestDirectories(context.Background(), nil, []string{primary, fallback}, backup.Limits{}, func(event backup.AuditEvent) {
		if event.Action == "backup.tested" {
			tested = append(tested, event.Filename)
		}
	}, promptSecret, os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tested, []string{"zipcodes_backup_2026-12-27.tar.gz"}) {
		t.Fatalf("tested full backups = %v", tested)
	}
}

func TestBackupTestVerifiesPGPKeypairWithoutChangingLiveFiles(t *testing.T) {
	root := t.TempDir()
	configDir, dataDir, backupDir := filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "backups")
	securityDir := filepath.Join(configDir, "security")
	for _, directory := range []string{securityDir, dataDir, backupDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  security:\n    encryption_key: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dataDir, "server.db")
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, privateKey, publicKey, err := projectsecurity.GenerateProjectKey("Zipcodes Security <security@example.test>", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := projectsecurity.ProtectProjectPrivateKey(secrets["installation_secret"], privateKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{"pgp.priv.asc.enc": encryptedPrivate, "pgp.pub.asc": publicKey} {
		if err := os.WriteFile(filepath.Join(securityDir, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	filename, manifest, err := backup.Create(context.Background(), backup.Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, DataDir: dataDir, Password: "backup password", AppSecrets: map[string]string{"installation_secret": base64.StdEncoding.EncodeToString(secrets["installation_secret"])},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manifest.Contents, "app_secrets.json") || slices.Contains(manifest.Contents, "server.db") {
		t.Fatalf("remote-style backup contents = %v", manifest.Contents)
	}
	output := captureStdout(t, func() {
		if err := reportBackupPGPVerification(context.Background(), filename, "backup password", backup.Limits{}, manifest); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(output, "PGP keypair verified:") {
		t.Fatalf("backup verification output = %q", output)
	}
	for path, want := range map[string][]byte{
		filepath.Join(configDir, "server.yml"):         []byte("server:\n  port: 8080\n"),
		filepath.Join(securityDir, "pgp.priv.asc.enc"): encryptedPrivate,
		filepath.Join(securityDir, "pgp.pub.asc"):      publicKey,
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(want) {
			t.Errorf("live file %s changed: %q, %v", path, got, err)
		}
	}
}

func TestScheduledDailyAndHourlyBackupLifecycle(t *testing.T) {
	configDir, dataDir, backupDir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "server.db")
	db, err := database.Initialize(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close backup test database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.Cleanup.DiskThreshold = 100
	cfg.Backup.Retention.KeepWeekly = 1
	cfg.Backup.Retention.KeepMonthly = 1
	cfg.Backup.Retention.KeepYearly = 1
	options, err := backupOptions(cfg, db, configDir, dataDir, backupDir, dbPath, "", false, false, mustBackupLimits(cfg.Server.Restore), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := runHourlyBackup(context.Background(), options, backupDir, ""); err != nil {
		t.Fatalf("hourly backup without a full base: %v", err)
	}
	if err := runDailyBackup(context.Background(), options, cfg, backupDir, ""); err != nil {
		t.Fatalf("daily backup: %v", err)
	}
	if err := runHourlyBackup(context.Background(), options, backupDir, ""); err != nil {
		t.Fatalf("hourly incremental backup: %v", err)
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("scheduled full/incremental backups = %v", entries)
	}
}

func TestBackupTestWithoutFilenameVerifiesFullAndPresentIncrementals(t *testing.T) {
	configDir, dataDir, backupDir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(filepath.Join(dataDir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close backup test database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.Cleanup.DiskThreshold = 100
	cfg.Backup.Retention.KeepWeekly = 1
	cfg.Backup.Retention.KeepMonthly = 1
	cfg.Backup.Retention.KeepYearly = 1
	options, err := backupOptions(cfg, db, configDir, dataDir, backupDir, filepath.Join(dataDir, "server.db"), "", false, false, mustBackupLimits(cfg.Server.Restore), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := runDailyBackup(context.Background(), options, cfg, backupDir, ""); err != nil {
		t.Fatalf("create full backup: %v", err)
	}
	if err := runHourlyBackup(context.Background(), options, backupDir, ""); err != nil {
		t.Fatalf("create hourly incremental: %v", err)
	}
	var verified []string
	err = runBackupTest(context.Background(), nil, backupDir, options.Limits, func(event backup.AuditEvent) {
		if event.Action == "backup.tested" {
			verified = append(verified, event.Filename)
		}
	})
	if err != nil {
		t.Fatalf("verify backup set: %v", err)
	}
	if !slices.Contains(verified, "zipcodes-hourly.tar.gz") || len(verified) != 2 {
		t.Fatalf("verified archives = %v, want newest full and hourly incremental", verified)
	}
}

func TestBackupTestUsesOnePasswordForMixedArchiveSet(t *testing.T) {
	root := t.TempDir()
	configDir, backupDir := filepath.Join(root, "config"), filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for filename, password := range map[string]string{
		"zipcodes_backup_2026-12-01.tar.gz": "",
		"zipcodes-daily.tar.gz.enc":         "one set password",
		"zipcodes-hourly.tar.gz.enc":        "one set password",
	} {
		if _, _, err := backup.Create(context.Background(), backup.Options{
			ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: filename, Password: password,
		}); err != nil {
			t.Fatalf("create %s: %v", filename, err)
		}
	}

	for _, test := range []struct {
		name        string
		lookupEnv   func(string) (string, bool)
		wantPrompts int
	}{
		{name: "prompt once", lookupEnv: func(string) (string, bool) { return "", false }, wantPrompts: 1},
		{name: "environment password", lookupEnv: func(name string) (string, bool) {
			if name != "ZIPCODES_BACKUP_PASSWORD" {
				t.Errorf("password environment lookup = %q", name)
			}
			return "one set password", true
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			promptCount := 0
			verified := make(map[string]bool)
			var promptError error
			output := captureStdout(t, func() {
				err := runBackupTestWithPrompt(context.Background(), nil, backupDir, backup.Limits{}, func(event backup.AuditEvent) {
					if event.Action == "backup.tested" {
						verified[event.Filename] = true
					}
				}, func(prompt string) (string, error) {
					promptCount++
					if !strings.Contains(strings.ToLower(prompt), "all selected encrypted") {
						t.Errorf("set password prompt does not describe the selected archive set: %q", prompt)
					}
					return "one set password", promptError
				}, test.lookupEnv)
				if err != nil {
					t.Errorf("verify selected archive set: %v", err)
				}
			})
			if test.name == "prompt once" && promptCount != test.wantPrompts {
				t.Errorf("password prompts = %d, want %d", promptCount, test.wantPrompts)
			}
			if test.name == "environment password" && promptCount != 0 {
				t.Errorf("environment password prompted %d times", promptCount)
			}
			if len(verified) != 3 {
				t.Errorf("verified archives = %v, want plain full and both encrypted incrementals; output: %s", verified, output)
			}
		})
	}
}

func TestRestoreArchivePasswordInputsPreferEnvironmentWithoutPrompt(t *testing.T) {
	prompted := false
	password, prompt := restoreArchivePasswordInputs("en", func(name string) (string, bool) {
		if name != "ZIPCODES_BACKUP_PASSWORD" {
			t.Errorf("archive password variable = %q", name)
		}
		return "archive password", true
	}, func(string) (string, error) {
		prompted = true
		return "", errors.New("unexpected prompt")
	})
	if password != "archive password" || prompt != nil || prompted {
		t.Fatalf("environment password inputs = %q, prompt=%t, prompted=%t", password, prompt != nil, prompted)
	}
}

func TestRestoreArchivePasswordInputsPromptWhenEnvironmentIsAbsent(t *testing.T) {
	var promptText string
	password, prompt := restoreArchivePasswordInputs("en", func(string) (string, bool) { return "", false }, func(text string) (string, error) {
		promptText = text
		return "prompted password", nil
	})
	if password != "" || prompt == nil {
		t.Fatalf("missing environment password inputs = %q, prompt=%t", password, prompt != nil)
	}
	got, err := prompt()
	if err != nil || got != "prompted password" || promptText == "" {
		t.Fatalf("prompt result = %q, %v; text=%q", got, err, promptText)
	}
}

func TestRegisterBackupTasksPersistsAndDisablesConfiguredTasks(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close backup test database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["backup_daily"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "0 3 * * *", RetryOnFail: true, RetryDelay: "2m"}
	cfg.Server.Scheduler.Tasks["backup_hourly"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "@hourly"}
	taskScheduler := scheduler.New()
	registerBackupTasks(taskScheduler, db, cfg, t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "db.sqlite"), nil)
	tasks := taskScheduler.GetTasks()
	if len(tasks) != 2 {
		t.Fatalf("registered backup tasks = %+v", tasks)
	}
	for _, task := range tasks {
		switch task.Name {
		case "backup_daily":
			if !task.Enabled || task.Interval != 24*time.Hour || task.NextRunFunc == nil || !task.RetryOnFail || task.RetryDelay != 2*time.Minute {
				t.Errorf("daily task = %+v", task)
			}
		case "backup_hourly":
			if task.Enabled || task.Interval != time.Hour || task.NextRunFunc == nil {
				t.Errorf("hourly task = %+v", task)
			}
		default:
			t.Errorf("unexpected task %q", task.Name)
		}
	}
}

func TestBackupPGPLockFailureIsPersistedAsScheduledFailure(t *testing.T) {
	root := t.TempDir()
	configDir, dataDir, backupDir := filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  scheduler:\n    tasks:\n      backup_daily:\n        enabled: true\n        schedule: '@every 1h'\n        retry_on_fail: true\n        retry_delay: 2m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "security"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close backup test database: %v", err)
		}
	}()
	if err := db.SaveScheduledTaskWithSchedule("backup_daily", "@every 1h", time.Now().Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	for attempt := range 3 {
		started := time.Now().Add(time.Duration(attempt-3) * time.Minute)
		if err := db.RecordScheduledTaskRun("backup_daily", started, started.Add(time.Second), errors.New("previous backup failure")); err != nil {
			t.Fatal(err)
		}
	}
	tasks := scheduler.New()
	var notificationEvents []string
	tasks.SetErrorHandler(func(name string, err error) {
		if err != nil {
			if event := schedulerFailureNotification(name, cfg); event != "" {
				notificationEvents = append(notificationEvents, event)
			}
		}
	})
	registerBackupTasksWithNotifier(tasks, db, cfg, configDir, filepath.Join(configDir, "security"), dataDir, backupDir, filepath.Join(dataDir, "server.db"), func(_ context.Context, _ *config.ServerConfig, template string, _ map[string]string, _ time.Duration) {
		notificationEvents = append(notificationEvents, template)
	})
	if err := tasks.RunNow("backup_daily"); err == nil || !strings.Contains(err.Error(), "security") {
		t.Fatalf("RunNow() error = %v, want PGP lock failure", err)
	}
	state, exists, err := db.GetScheduledTask("backup_daily")
	if err != nil || !exists || state.LastStatus != "failed" || state.FailCount != 4 {
		t.Fatalf("backup task state = %+v, exists=%t, err=%v; want three restored failures plus this failure", state, exists, err)
	}
	if len(notificationEvents) != 1 || notificationEvents[0] != "backup_failed" {
		t.Fatalf("backup failure notifications = %v; want one backup_failed event", notificationEvents)
	}
}

func TestBackupOptionsAndPolicyMapping(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Compliance.HIPAA = true
	cfg.Backup.Retention.MaxTotalSize = "1GB"
	cfg.Server.SSL.Cert = "ssl/cert.pem"
	cfg.Server.SSL.Key = "ssl/key.pem"
	cfg.Server.Logs.Remote.Syslog.TLSCAFile = "ssl/collector-ca.pem"
	cfg.Server.Logs.Remote.Syslog.TLSClientCert = "ssl/collector-client.pem"
	cfg.Server.Logs.Remote.Syslog.TLSClientKey = "ssl/collector-key.pem"
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	options, err := backupOptions(cfg, db, "/config", "/data", "/backup", "/data/server.db", "secret", true, true, backup.Limits{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if options.ProjectName == "" || !options.ComplianceEnabled || !options.IncludeSSL || !options.IncludeData || options.Password != "secret" {
		t.Fatalf("backup options lost configured values: %+v", options)
	}
	wantCert, wantKey := cfg.Server.SSL.Cert, cfg.Server.SSL.Key
	if !filepath.IsAbs(wantCert) {
		wantCert = filepath.Join("/config", wantCert)
	}
	if !filepath.IsAbs(wantKey) {
		wantKey = filepath.Join("/config", wantKey)
	}
	if options.TLSFiles["server_ssl_cert"] != wantCert || options.TLSFiles["server_ssl_key"] != wantKey {
		t.Fatalf("relative TLS references were not resolved: %+v", options.TLSFiles)
	}
	for name, relative := range map[string]string{
		"syslog_tls_ca": "ssl/collector-ca.pem", "syslog_tls_cert": "ssl/collector-client.pem", "syslog_tls_key": "ssl/collector-key.pem",
	} {
		if got, want := options.TLSFiles[name], filepath.Join("/config", relative); got != want {
			t.Errorf("%s reference = %q, want %q", name, got, want)
		}
	}
	policy := retentionPolicy(cfg, t.TempDir(), "secret", nil, time.Unix(1, 0))
	if policy.MaxTotalSize <= 0 || policy.MaxBackups != cfg.Backup.Retention.MaxBackups || policy.Now.Unix() != 1 {
		t.Fatalf("backup retention policy = %+v", policy)
	}
}

func TestBackupDirectoryOverrideAndContainerDefault(t *testing.T) {
	override := filepath.Join(t.TempDir(), "backups")
	t.Setenv("BACKUP_DIR", override)
	if got := resolveBackupDir(t.TempDir()); got != override {
		t.Fatalf("backup directory override = %q, want %q", got, override)
	}
	t.Setenv("BACKUP_DIR", "")
	if paths.IsContainer() {
		if got := resolveBackupDir(t.TempDir()); got != filepath.Join("/data", "backups", paths.ProjectName) {
			t.Fatalf("container backup directory = %q", got)
		}
	}
}

func TestBackupSchedulingHelpers(t *testing.T) {
	for schedule, want := range map[string]time.Duration{
		"@hourly": time.Hour, "@daily": 24 * time.Hour, "@weekly": 7 * 24 * time.Hour,
		"@monthly": 30 * 24 * time.Hour, "@every 5m": 5 * time.Minute, "invalid": 24 * time.Hour,
	} {
		if got := scheduledInterval(schedule); got != want {
			t.Errorf("scheduledInterval(%q) = %s, want %s", schedule, got, want)
		}
	}
	location := schedulerLocation("UTC")
	base := time.Date(2026, time.January, 2, 1, 30, 0, 0, time.UTC)
	for schedule, want := range map[string]time.Time{
		"@every 15m": base.Add(15 * time.Minute),
		"@hourly":    time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC),
		"@daily":     time.Date(2026, time.January, 3, 0, 0, 0, 0, time.UTC),
		"0 2 * * *":  time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC),
	} {
		if got := nextScheduledRun(base, schedule, location); !got.Equal(want) {
			t.Errorf("nextScheduledRun(%q) = %s, want %s", schedule, got, want)
		}
	}
	if got := schedulerLocation("invalid/zone"); got == nil {
		t.Fatal("invalid timezone returned nil")
	}
}

func TestCronFieldMatchesValidatesAndMatches(t *testing.T) {
	for field, want := range map[string]struct {
		value   int
		matches bool
	}{
		"*":     {value: 6, matches: true},
		"2,4,6": {value: 6, matches: true},
		"1-8/2": {value: 5, matches: true},
		"*/5":   {value: 5, matches: true},
		"3":     {value: 4, matches: false},
	} {
		got, valid := cronFieldMatches(field, want.value, 0, 59)
		if !valid || got != want.matches {
			t.Errorf("cronFieldMatches(%q, %d) = %t, %t", field, want.value, got, valid)
		}
	}
	for _, field := range []string{"60", "5-2", "*/0", "*/bad", "1,x"} {
		if _, valid := cronFieldMatches(field, 1, 0, 59); valid {
			t.Errorf("invalid cron field %q was accepted", field)
		}
	}
}

func TestComplianceEnabledAndRestoreConfirmation(t *testing.T) {
	if complianceEnabled(config.ComplianceConfig{}) {
		t.Fatal("empty compliance configuration was enabled")
	}
	for _, enabled := range []func(*config.ComplianceConfig){
		func(value *config.ComplianceConfig) { value.GDPR = true },
		func(value *config.ComplianceConfig) { value.CCPA = true },
		func(value *config.ComplianceConfig) { value.HIPAA = true },
		func(value *config.ComplianceConfig) { value.SOC2 = true },
		func(value *config.ComplianceConfig) { value.PCIDSS = true },
		func(value *config.ComplianceConfig) { value.ISO27001 = true },
		func(value *config.ComplianceConfig) { value.FedRAMP = true },
		func(value *config.ComplianceConfig) { value.LGPD = true },
		func(value *config.ComplianceConfig) { value.PIPEDA = true },
		func(value *config.ComplianceConfig) { value.APPI = true },
		func(value *config.ComplianceConfig) { value.PDPA = true },
	} {
		value := config.ComplianceConfig{}
		enabled(&value)
		if !complianceEnabled(value) {
			t.Errorf("compliance flag did not enable compliance: %+v", value)
		}
	}
	previous := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString("RESTORE\n"); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = previous; _ = reader.Close() })
	var confirmed bool
	var confirmErr error
	output := captureStdout(t, func() { confirmed, confirmErr = confirmRestore("es") })
	if confirmErr != nil || !confirmed || !strings.Contains(output, "La restauración SOBRESCRIBIRÁ") {
		t.Fatalf("confirmRestore() = %t, %v, output %q", confirmed, confirmErr, output)
	}
}
