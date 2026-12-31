package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/ssl"
	"gopkg.in/yaml.v3"
)

func backupTestDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv("PROJECT_TMP_DIR")
	if root == "" {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			t.Fatal("project module path is unavailable")
		}
		parts := strings.Split(info.Main.Path, "/")
		if len(parts) < 2 {
			t.Fatalf("unexpected project module path %q", info.Main.Path)
		}
		tempRoot := os.Getenv("TMPDIR")
		if tempRoot == "" {
			tempRoot = filepath.Join(os.Getenv("HOME"), ".local", "tmp")
		}
		root = filepath.Join(tempRoot, parts[len(parts)-2], parts[len(parts)-1])
	}
	runs := filepath.Join(root, "runs")
	if err := os.MkdirAll(runs, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(runs, filepath.Base(root)+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Errorf("remove test run directory: %v", err)
		}
	})
	return directory
}

func TestLatestFullFilenameUsesDateAndModificationTime(t *testing.T) {
	directory := backupTestDir(t)
	files := map[string]time.Time{
		"zipcodes_backup_2026-11-24.tar.gz":        time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC),
		"zipcodes_backup_2026-11-25.tar.gz.enc":    time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC),
		"zipcodes_backup_2026-11-25.tar.gz":        time.Date(2026, 11, 25, 1, 0, 0, 0, time.UTC),
		"zipcodes_backup_2026-11-25_120000.tar.gz": time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC),
		"zipcodes-daily.tar.gz":                    time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC),
	}
	for name, modified := range files {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LatestFullFilename(directory, "zipcodes")
	if err != nil {
		t.Fatal(err)
	}
	if got != "zipcodes_backup_2026-11-25_120000.tar.gz" {
		t.Fatalf("LatestFullFilename() = %q", got)
	}
}

func TestVerifyBackupSetTestsLatestFullAndRollingIncremental(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	tempRoot := filepath.Join(root, "tmp")
	for _, directory := range []string{configDir, backupDir, tempRoot} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	serverConfig := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseName := "zipcodes_backup_2026-11-29.tar.gz"
	basePath, _, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir,
		Filename: baseName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateIncremental(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir,
		Filename: "zipcodes-daily.tar.gz",
	}, filepath.Base(basePath)); err != nil {
		t.Fatal(err)
	}
	var extracted []string
	results, err := VerifyBackupSet(context.Background(), BackupTestOptions{
		Directory: backupDir, ProjectName: "zipcodes", TempRoot: tempRoot,
		ValidateExtracted: func(_ context.Context, directory string, files map[string][]byte) error {
			if _, err := os.Stat(filepath.Join(directory, "server.yml")); err != nil {
				return err
			}
			if len(files) == 0 {
				return errors.New("no extracted files")
			}
			extracted = append(extracted, directory)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || len(extracted) != 2 {
		t.Fatalf("backup set result count = %d, extracted count = %d", len(results), len(extracted))
	}
	for _, result := range results {
		if result.Err != nil {
			t.Errorf("backup %s failed: %v", result.Filename, result.Err)
		}
	}
	for _, directory := range extracted {
		if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary extraction directory remains: %s (%v)", directory, err)
		}
	}
}

func TestRemoteDatabaseCacheIsNotIncludedInBackups(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(root, "cache.db")
	if err := os.WriteFile(cachePath, []byte("derived cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := collectFiles(context.Background(), Options{
		ProjectName: "zipcodes", ConfigDir: configDir, DatabasePath: cachePath,
		RemoteDatabase: true, DatabaseDriver: "libsql", Limits: normalizedLimits(Limits{}), fileMtimes: make(map[string]int64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := files["server.db"]; exists {
		t.Fatal("remote derived SQLite cache was included in the backup")
	}
}

func TestManifestSourceDriverUsesNormalizedDatabaseNames(t *testing.T) {
	for input, want := range map[string]string{
		"sqlite": "sqlite", "sqlite3": "sqlite", "turso": "libsql", "postgresql": "postgres",
		"mariadb": "mysql", "sqlserver": "mssql", "mssql": "mssql",
	} {
		if got := NormalizeSourceDriver(input); got != want {
			t.Errorf("NormalizeSourceDriver(%q) = %q, want %q", input, got, want)
		}
		manifest := buildManifest(map[string][]byte{"server.yml": []byte("server: {}\n")}, Options{
			RemoteDatabase: true,
			DatabaseDriver: input,
		})
		if manifest.SourceDriver != want {
			t.Errorf("remote manifest source_driver for %q = %q, want %q", input, manifest.SourceDriver, want)
		}
	}
	if got := buildManifest(map[string][]byte{"server.yml": []byte("server: {}\n")}, Options{}).SourceDriver; got != "sqlite" {
		t.Fatalf("local manifest source_driver = %q, want sqlite", got)
	}
	if err := validateOptions(Options{ProjectName: "zipcodes", BackupDir: "/tmp/backups", ConfigDir: "/tmp/config", RemoteDatabase: true}); err == nil {
		t.Fatal("remote backup without a source driver was accepted")
	}
}

func TestRemoteRestoreSeedsOnlySQLiteSourceAndChecksEveryDatabase(t *testing.T) {
	cases := []struct {
		name       string
		driver     string
		wantSeeded bool
	}{
		{name: "sqlite source", driver: "sqlite", wantSeeded: true},
		{name: "remote source", driver: "postgres"},
		{name: "manifest without source driver is rejected", driver: ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			root := backupTestDir(t)
			configDir, dataDir := filepath.Join(root, "config"), filepath.Join(root, "data")
			for _, directory := range []string{configDir, dataDir} {
				if err := os.MkdirAll(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string][]byte{"server.db": []byte("sqlite snapshot"), "server.yml": []byte("server: {}\n")}
			manifest := buildManifest(files, Options{})
			manifest.SourceDriver = test.driver
			archive, err := encodeArchive(files, manifest)
			if err != nil {
				t.Fatal(err)
			}
			filename := filepath.Join(root, "restore.tar.gz")
			if err := os.WriteFile(filename, archive, 0o600); err != nil {
				t.Fatal(err)
			}
			integrityChecks, seedCalls := 0, 0
			options := RestoreOptions{
				ConfigDir: configDir, DataDir: dataDir, RemoteDatabase: true,
				Authorization:          RestoreAuthorization{RunningAsRoot: true, Confirmed: true},
				DatabaseIntegrityCheck: func(context.Context, []byte) error { integrityChecks++; return nil },
			}
			if test.wantSeeded {
				options.SeedRemoteDatabaseIfEmpty = func(context.Context, []byte) error { seedCalls++; return nil }
			}
			if test.driver == "" {
				if _, err := Restore(context.Background(), filename, options); err == nil || !strings.Contains(err.Error(), "unsupported source driver") {
					t.Fatalf("legacy manifest restore error = %v, want unsupported source driver", err)
				}
				return
			}
			if _, err := Restore(context.Background(), filename, options); err != nil {
				t.Fatal(err)
			}
			if integrityChecks != 1 {
				t.Errorf("database integrity checks = %d, want 1", integrityChecks)
			}
			wantSeedCalls := 0
			if test.wantSeeded {
				wantSeedCalls = 1
			}
			if seedCalls != wantSeedCalls {
				t.Errorf("remote seed calls = %d, want %d", seedCalls, wantSeedCalls)
			}
			if _, err := os.Stat(filepath.Join(dataDir, "db", "server.db")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("remote restore created a local server.db: %v", err)
			}
		})
	}
}

func TestRestoreLimitsRejectOversizedArchiveAndExpansion(t *testing.T) {
	root := backupTestDir(t)
	configDir, backupDir := filepath.Join(root, "config"), filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filename, _, err := Create(context.Background(), Options{ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	archiveLimitErr := verifyErrorForTest(filename, Limits{MaxArchiveSize: 1})
	if archiveLimitErr == nil || !strings.Contains(archiveLimitErr.Error(), "ERR_RESTORE_LIMIT") {
		t.Errorf("archive limit error = %v", archiveLimitErr)
	}
	expansionLimitErr := verifyErrorForTest(filename, Limits{MaxExpandedSize: 1})
	if expansionLimitErr == nil || !strings.Contains(expansionLimitErr.Error(), "ERR_RESTORE_LIMIT") {
		t.Errorf("expansion limit error = %v", expansionLimitErr)
	}
}

func verifyErrorForTest(filename string, limits Limits) error {
	_, err := Verify(context.Background(), filename, "", limits)
	return err
}

func TestCreateVerifyAndRestore(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	securityDir := filepath.Join(configDir, "security")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"pgp.pub.asc":             "public-key",
		"pgp.priv.asc.enc":        "encrypted-private-key",
		"keyservers.state":        "{}\n",
		"pgp.priv.old.asc.enc":    "retired-key",
		"pgp.pub.asc.new":         "staged-public-key",
		".pgp.rollback.private":   "rollback-key",
		".pgp.rotation.committed": "committed\n",
	} {
		if err := os.WriteFile(filepath.Join(securityDir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.d", "local.yml"), []byte("enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: operator-secret\n  database:\n    token: database-secret\n  security:\n    encryption_key: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\nbackup:\n  encryption:\n    password: backup-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filename, manifest, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", AppVersion: "1.2.3", BackupDir: backupDir,
		ConfigDir: configDir, Password: "correct horse battery staple", AppSecrets: map[string]string{"installation_secret": "backup-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.Encrypted || manifest.Type != "full" {
		t.Fatalf("unexpected manifest metadata: %#v", manifest)
	}
	for _, entry := range manifest.Files {
		if entry.Path == "server.yml" {
			info, statErr := os.Stat(filepath.Join(configDir, "server.yml"))
			if statErr != nil || entry.Mtime != info.ModTime().Unix() {
				t.Fatalf("server.yml mtime = %d, source = %v (%v)", entry.Mtime, info, statErr)
			}
		}
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil || strings.Contains(string(manifestJSON), `"checksum"`) || !strings.Contains(string(manifestJSON), `"sha256"`) {
		t.Fatalf("manifest does not use canonical sha256 field: %s, %v", manifestJSON, err)
	}
	for _, excluded := range []string{"security/pgp.priv.old.asc.enc", "security/pgp.pub.asc.new", "security/.pgp.rollback.private", "security/.pgp.rotation.committed"} {
		for _, archived := range manifest.Files {
			if archived.Path == excluded {
				t.Errorf("transient or retired PGP key file %q was archived", excluded)
			}
		}
	}
	verified, err := Verify(context.Background(), filename, "correct horse battery staple", Limits{})
	if err != nil || verified.Checksum != manifest.Checksum {
		t.Fatalf("Verify() = %#v, %v", verified, err)
	}
	archiveBytes, err := readBoundedFile(filename, normalizedLimits(Limits{}).MaxArchiveSize)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := decodeArchive(context.Background(), archiveBytes, "correct horse battery staple", normalizedLimits(Limits{}))
	if err != nil {
		t.Fatal(err)
	}
	archivedSecrets := string(payload.files["secrets.yml"])
	if strings.Contains(archivedSecrets, "operator-secret") || strings.Contains(archivedSecrets, "backup-secret") || !strings.Contains(archivedSecrets, "database-secret") {
		t.Fatalf("backup secrets.yml did not redact only the operator token and backup password: %q", archivedSecrets)
	}
	if _, err := Verify(context.Background(), filename, "wrong", Limits{}); err == nil {
		t.Fatal("Verify accepted an incorrect password")
	}
	serverSentinel := []byte("server:\n  port: 9090\n")
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), serverSentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), filename, RestoreOptions{ConfigDir: configDir, DataDir: dataDir, Password: "correct horse battery staple", Authorization: RestoreAuthorization{RunningAsRoot: true, Confirmed: true}}); err == nil {
		t.Fatal("encrypted restore without a new scheduled-backup password succeeded")
	}
	if got, err := os.ReadFile(filepath.Join(configDir, "server.yml")); err != nil || !bytes.Equal(got, serverSentinel) {
		t.Fatalf("failed restore changed server.yml: %q, %v", got, err)
	}
	restoredSecrets := map[string]string(nil)
	if _, err := Restore(context.Background(), filename, RestoreOptions{ConfigDir: configDir, DataDir: dataDir, Password: "correct horse battery staple", NewBackupPassword: "new scheduled password", Authorization: RestoreAuthorization{RunningAsRoot: true, Confirmed: true}, RestoreAppSecrets: func(secrets map[string]string) error { restoredSecrets = secrets; return nil }}); err != nil {
		t.Fatal(err)
	}
	if restoredSecrets["installation_secret"] != "backup-secret" {
		t.Fatalf("restored application secrets = %#v", restoredSecrets)
	}
	secretsYAML, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secretsYAML), "new scheduled password") || !strings.Contains(string(secretsYAML), "enc:v1:") {
		t.Fatalf("scheduled-backup password was not stored encrypted: %s", secretsYAML)
	}
	encryptionKey, _ := hex.DecodeString("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	var restoredDocument yaml.Node
	if err := yaml.Unmarshal(secretsYAML, &restoredDocument); err != nil {
		t.Fatal(err)
	}
	backupSettings := yamlMappingValue(restoredDocument.Content[0], "backup")
	encryptionSettings := yamlMappingValue(backupSettings, "encryption")
	encryptedPassword := yamlMappingValue(encryptionSettings, "password")
	if encryptedPassword == nil {
		t.Fatal("restored secrets.yml has no scheduled-backup password")
	}
	decryptedPassword, err := ssl.DecryptCredential(encryptionKey, encryptedPassword.Value)
	if err != nil || decryptedPassword != "new scheduled password" {
		t.Fatalf("decrypted scheduled-backup password = %q, %v", decryptedPassword, err)
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "server.d", "local.yml"))
	if err != nil || string(contents) != "enabled: true\n" {
		t.Fatalf("restored drop-in = %q, %v", contents, err)
	}
	for name, want := range map[string]string{"pgp.pub.asc": "public-key", "pgp.priv.asc.enc": "encrypted-private-key", "keyservers.state": "{}\n"} {
		contents, err := os.ReadFile(filepath.Join(securityDir, name))
		if err != nil || string(contents) != want {
			t.Fatalf("restored security file %s = %q, %v", name, contents, err)
		}
	}
}

func TestRemoteRestoreKeyMismatchKeepsLivePGPFilesAndApplicationSecrets(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	securityDir := filepath.Join(configDir, "security")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"server.yml":                "server:\n  port: 8080\n",
		"security/pgp.pub.asc":      "archived-public-key",
		"security/pgp.priv.asc.enc": "archived-encrypted-private-key",
	} {
		path := filepath.Join(configDir, filepath.FromSlash(name))
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	filename, _, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir,
		AppSecrets: map[string]string{"installation_secret": "archived-installation-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	restoreConfigDir := filepath.Join(root, "restore-config")
	restoreSecurityDir := filepath.Join(restoreConfigDir, "security")
	if err := os.MkdirAll(restoreSecurityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{"pgp.pub.asc": "live-public-key", "pgp.priv.asc.enc": "live-encrypted-private-key"} {
		if err := os.WriteFile(filepath.Join(restoreSecurityDir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restoredSecrets, audited, warned := false, false, false
	_, err = Restore(context.Background(), filename, RestoreOptions{
		ConfigDir: restoreConfigDir, DataDir: filepath.Join(root, "data"), RemoteDatabase: true,
		Authorization:     RestoreAuthorization{RunningAsRoot: true, Confirmed: true},
		RestoreAppSecrets: func(map[string]string) error { restoredSecrets = true; return nil },
		RemoteKeyMaterialCheck: func(context.Context, map[string][]byte, map[string]string) (bool, string, error) {
			return false, "fingerprint differs", nil
		},
		Warning: func(message string) { warned = strings.Contains(message, "restore.key_material_kept") },
		Audit: func(event AuditEvent) {
			if event.Action == "restore.key_material_kept" && event.Level == "warn" {
				audited = true
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if restoredSecrets || !audited || !warned {
		t.Fatalf("restore effects: secrets restored=%t, warning=%t, audit=%t", restoredSecrets, warned, audited)
	}
	for name, want := range map[string]string{"pgp.pub.asc": "live-public-key", "pgp.priv.asc.enc": "live-encrypted-private-key"} {
		contents, err := os.ReadFile(filepath.Join(restoreSecurityDir, name))
		if err != nil || string(contents) != want {
			t.Fatalf("live key file %s = %q, %v", name, contents, err)
		}
	}
	contents, err := os.ReadFile(filepath.Join(restoreConfigDir, "server.yml"))
	if err != nil || string(contents) != "server:\n  port: 8080\n" {
		t.Fatalf("non-key archive file was not restored: %q, %v", contents, err)
	}
}

func TestRestorePreservesTopLevelFileSymlinks(t *testing.T) {
	root := backupTestDir(t)
	sourceConfig := filepath.Join(root, "source-config")
	sourceData := filepath.Join(root, "source-data")
	backupDir := filepath.Join(root, "backups")
	for _, directory := range []string{sourceConfig, sourceData, backupDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "server.yml"), []byte("server:\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "secrets.yml"), []byte("server:\n  security:\n    encryption_key: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceDatabase := filepath.Join(sourceData, "server.db")
	databaseContents := []byte("restored sqlite contents")
	if err := os.WriteFile(sourceDatabase, databaseContents, 0o600); err != nil {
		t.Fatal(err)
	}
	archive, _, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: sourceConfig,
		DatabasePath:           sourceDatabase,
		DatabaseIntegrityCheck: func(context.Context, []byte) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	restoreConfig := filepath.Join(root, "restore-config")
	restoreData := filepath.Join(root, "restore-data")
	external := filepath.Join(root, "external")
	for _, directory := range []string{restoreConfig, restoreData, filepath.Join(restoreData, "db"), external} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	targetServer := filepath.Join(external, "server.yml")
	targetSecrets := filepath.Join(external, "secrets.yml")
	targetDatabase := filepath.Join(external, "server.db")
	for path, contents := range map[string]string{
		targetServer:   "server:\n  port: 9090\n",
		targetSecrets:  "sentinel: old-secrets\n",
		targetDatabase: "old database",
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	serverLink := filepath.Join(restoreConfig, "server.yml")
	secretsLink := filepath.Join(restoreConfig, "secrets.yml")
	databaseLink := filepath.Join(restoreData, "db", "server.db")
	for link, target := range map[string]string{
		serverLink: targetServer, secretsLink: targetSecrets, databaseLink: targetDatabase,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}

	if _, err := Restore(context.Background(), archive, RestoreOptions{
		ConfigDir: restoreConfig, DataDir: restoreData, DatabasePath: databaseLink,
		Authorization:          RestoreAuthorization{RunningAsRoot: true, Confirmed: true},
		DatabaseIntegrityCheck: func(context.Context, []byte) error { return nil },
		RestoreAppSecrets:      func(map[string]string) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		serverLink: targetServer, secretsLink: targetSecrets, databaseLink: targetDatabase,
	} {
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("restored path %s info = %v, error = %v; want original symlink", link, info, err)
		}
		got, err := os.Readlink(link)
		if err != nil || got != target {
			t.Fatalf("restored symlink %s target = %q, error = %v; want %q", link, got, err, target)
		}
	}
	serverContents, err := os.ReadFile(targetServer)
	if err != nil || string(serverContents) != "server:\n  port: 8081\n" {
		t.Fatalf("restored server.yml target = %q, error = %v", serverContents, err)
	}
	secretsContents, err := os.ReadFile(targetSecrets)
	if err != nil || !strings.Contains(string(secretsContents), "encryption_key:") || strings.Contains(string(secretsContents), "old-secrets") {
		t.Fatalf("restored secrets.yml target = %q, error = %v", secretsContents, err)
	}
	if got, err := os.ReadFile(targetDatabase); err != nil || !bytes.Equal(got, databaseContents) {
		t.Fatalf("restored database target = %q, error = %v", got, err)
	}
}

func TestRestoreCreatesDanglingTopLevelSymlinkTargets(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	external := filepath.Join(root, "external")
	for _, directory := range []string{configDir, dataDir, filepath.Join(dataDir, "db"), external} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	serverLink := filepath.Join(configDir, "server.yml")
	secretsLink := filepath.Join(configDir, "secrets.yml")
	databaseLink := filepath.Join(dataDir, "db", "server.db")
	serverTarget := filepath.Join(external, "server.yml")
	secretsTarget := filepath.Join(external, "secrets.yml")
	databaseTarget := filepath.Join(external, "server.db")
	for link, target := range map[string]string{
		serverLink: serverTarget, secretsLink: secretsTarget, databaseLink: databaseTarget,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}
	files, err := mapRestoreTargets(map[string][]byte{
		"server.yml":  []byte("server: {}\n"),
		"secrets.yml": []byte("server: {}\n"),
		"server.db":   []byte("database"),
	}, RestoreOptions{ConfigDir: configDir, DataDir: dataDir, DatabasePath: databaseLink})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{serverTarget, secretsTarget, databaseTarget} {
		if _, ok := files[target]; !ok {
			t.Errorf("restore map does not use resolved target %s", target)
		}
	}
	if err := installFilesAtomically(context.Background(), files); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		serverLink: serverTarget, secretsLink: secretsTarget, databaseLink: databaseTarget,
	} {
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("dangling link %s info = %v, error = %v; want original symlink", link, info, err)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("dangling symlink target %s was not created: %v", target, err)
		}
	}
}

func TestRestoreRejectsUnsupportedYamlDropInArchivePath(t *testing.T) {
	root := backupTestDir(t)
	_, err := mapRestoreTargets(map[string][]byte{"yaml.d/operator.yml": []byte("server: {}\n")}, RestoreOptions{
		ConfigDir: filepath.Join(root, "config"),
		DataDir:   filepath.Join(root, "data"),
	})
	if err == nil || !strings.Contains(err.Error(), "not a supported restore destination") {
		t.Fatalf("restore accepted unsupported yaml.d path: %v", err)
	}
}

func TestRestoreRejectsNestedSymlinkTarget(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	external := filepath.Join(root, "external")
	for _, directory := range []string{filepath.Join(dataDir, "assets"), configDir, external} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(external, "logo.svg")
	if err := os.WriteFile(target, []byte("live asset"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dataDir, "assets", "logo.svg")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	files, err := mapRestoreTargets(map[string][]byte{"assets/logo.svg": []byte("archived asset")}, RestoreOptions{ConfigDir: configDir, DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := installFilesAtomically(context.Background(), files); err == nil {
		t.Fatal("restore replaced a nested asset symlink")
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("nested asset path info = %v, error = %v; want original symlink", info, err)
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != "live asset" {
		t.Fatalf("nested symlink target changed: %q, %v", contents, err)
	}
}

func TestCollectFilesIncludesBrandingAssetsWithoutDataFlag(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	assetsDir := filepath.Join(dataDir, "assets")
	for _, directory := range []string{configDir, assetsDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.svg"), []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := collectFiles(context.Background(), Options{ConfigDir: configDir, DataDir: dataDir, Limits: normalizedLimits(Limits{})})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files["assets/logo.svg"]); got != "<svg/>" {
		t.Fatalf("branding asset backup content = %q", got)
	}
	if _, exists := files["data/assets/logo.svg"]; exists {
		t.Fatal("branding assets were duplicated in the optional data tree")
	}
}

func TestCollectFilesDataFlagExcludesAssetsAndDatabaseArtifacts(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	assetsDir := filepath.Join(dataDir, "assets")
	databaseDir := filepath.Join(dataDir, "db")
	for _, directory := range []string{configDir, assetsDir, databaseDir, filepath.Join(dataDir, "other")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.svg"), []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "other", "payload.dat"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	if err := os.WriteFile(databasePath, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(databasePath+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := collectFiles(context.Background(), Options{ConfigDir: configDir, DataDir: dataDir, DatabasePath: databasePath, IncludeData: true, Limits: normalizedLimits(Limits{})})
	if err != nil {
		t.Fatal(err)
	}
	if string(files["data/other/payload.dat"]) != "data" || string(files["assets/logo.svg"]) != "<svg/>" {
		t.Fatalf("data backup content missing: %#v", files)
	}
	for _, name := range []string{"data/assets/logo.svg", "data/db/server.db", "data/db/server.db-wal"} {
		if _, exists := files[name]; exists {
			t.Errorf("duplicate or database artifact %q included in data backup", name)
		}
	}
}

func TestCollectFilesReadsBrandingFileSymlinksWithoutChangingThem(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	assetsDir := filepath.Join(root, "data", "assets")
	external := filepath.Join(root, "external.svg")
	for _, directory := range []string{configDir, assetsDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(external, []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(assetsDir, "logo.svg")
	if err := os.Symlink(external, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	files, err := collectFiles(context.Background(), Options{ConfigDir: configDir, DataDir: filepath.Dir(assetsDir), Limits: normalizedLimits(Limits{})})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files["assets/logo.svg"]); got != "<svg/>" {
		t.Fatalf("symlinked branding asset backup content = %q", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("branding asset link info = %v, %v; want preserved symlink", info, err)
	}
}

func TestCollectFilesReadsAppFileSymlinksWithoutChangingThem(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(dataDir, "db")
	for _, directory := range []string{configDir, databaseDir, filepath.Join(configDir, "server.d")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	externalConfig := filepath.Join(root, "external-server.yml")
	externalDropIn := filepath.Join(root, "external-dropin.yml")
	externalDatabase := filepath.Join(root, "external.db")
	for path, contents := range map[string]string{
		externalConfig:   "server:\n  title: linked\n",
		externalDropIn:   "server:\n  description: linked drop-in\n",
		externalDatabase: "sqlite database bytes",
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{
		filepath.Join(configDir, "server.yml"):              externalConfig,
		filepath.Join(configDir, "server.d", "10-link.yml"): externalDropIn,
		filepath.Join(databaseDir, "server.db"):             externalDatabase,
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}
	files, err := collectFiles(context.Background(), Options{ConfigDir: configDir, DataDir: dataDir, DatabasePath: filepath.Join(databaseDir, "server.db"), Limits: normalizedLimits(Limits{})})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"server.yml":           "server:\n  title: linked\n",
		"server.d/10-link.yml": "server:\n  description: linked drop-in\n",
		"server.db":            "sqlite database bytes",
	}
	for name, contents := range want {
		if got := string(files[name]); got != contents {
			t.Errorf("backup %s = %q, want %q", name, got, contents)
		}
	}
	for link := range links {
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("backup changed symlink %s: info=%v error=%v", link, info, err)
		}
	}
}

func TestRestoreWritesThroughTopLevelBrandingAssetsLink(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	external := filepath.Join(root, "external-assets")
	for _, directory := range []string{configDir, dataDir, external} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dataDir, "assets")
	if err := os.Symlink(external, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	files, err := mapRestoreTargets(map[string][]byte{"assets/logo.svg": []byte("restored image")}, RestoreOptions{ConfigDir: configDir, DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := installFilesAtomically(context.Background(), files); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(external, "logo.svg"))
	if err != nil || string(contents) != "restored image" {
		t.Fatalf("restored asset = %q, %v", contents, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("branding assets link info = %v, %v; want preserved symlink", info, err)
	}
}

func TestFullBackupDoesNotOverwriteExistingFile(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := Options{ProjectName: "zipcodes", AppVersion: "1.2.3", BackupDir: backupDir, ConfigDir: configDir, Filename: "manual.tar.gz"}
	first, _, err := Create(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Create(context.Background(), options); err == nil {
		t.Fatal("second full backup unexpectedly overwrote the existing file")
	}
	manifest, err := Verify(context.Background(), first, "", Limits{})
	if err != nil || manifest.Files[0].Size == 0 {
		t.Fatalf("original full backup changed after collision: manifest=%#v err=%v", manifest, err)
	}
	archive, err := readBoundedFile(first, normalizedLimits(Limits{}).MaxArchiveSize)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := decodeArchive(context.Background(), archive, "", normalizedLimits(Limits{}))
	if err != nil || string(payload.files["server.yml"]) != "server:\n  port: 8080\n" {
		t.Fatalf("original full archive content = %q, err=%v", payload.files["server.yml"], err)
	}
}

func TestVerifyRejectsUnsafeManifestPath(t *testing.T) {
	files := map[string][]byte{"server.yml": []byte("server: {}\n")}
	manifest := buildManifest(files, Options{ProjectName: "zipcodes"})
	manifest.Contents[0] = "../outside"
	if err := verifyManifest(files, manifest); err == nil {
		t.Fatal("verifyManifest accepted an unsafe content path")
	}
}

func TestManifestChecksumUsesSortedFileDigestLines(t *testing.T) {
	files := map[string][]byte{"b.txt": []byte("bravo"), "a.txt": []byte("alpha")}
	manifest := buildManifest(files, Options{ProjectName: "zipcodes"})
	a := sha256.Sum256(files["a.txt"])
	b := sha256.Sum256(files["b.txt"])
	lines := hex.EncodeToString(a[:]) + "  a.txt\n" + hex.EncodeToString(b[:]) + "  b.txt\n"
	want := sha256.Sum256([]byte(lines))
	if manifest.Checksum != hex.EncodeToString(want[:]) {
		t.Fatalf("manifest sha256 = %q, want canonical file-list hash %q", manifest.Checksum, hex.EncodeToString(want[:]))
	}
}

func TestEncryptedHeaderUsesCanonicalFieldsAndRejectsUnsafeParameters(t *testing.T) {
	archive, err := encryptArchive([]byte("payload"), "backup password", "")
	if err != nil {
		t.Fatal(err)
	}
	header, err := parseEncryptedArchiveHeader(archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(header.Raw) != 55 || len(header.KeyID) != 8 || header.Memory != 65536 || header.Iterations != 3 || header.Parallel != 4 {
		t.Fatalf("encrypted header fields = %#v, want 55-byte header, 8-byte key ID, and 65536/3/4 Argon2id values", header)
	}
	for _, character := range header.KeyID {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			t.Fatalf("key ID is not eight lowercase hexadecimal characters: %q", header.KeyID)
		}
	}
	minimumParameters := append([]byte(nil), archive...)
	binary.BigEndian.PutUint32(minimumParameters[21:25], 8192)
	binary.BigEndian.PutUint32(minimumParameters[25:29], 1)
	binary.BigEndian.PutUint32(minimumParameters[29:33], 1)
	if _, err := parseEncryptedArchiveHeader(minimumParameters); err != nil {
		t.Fatalf("encrypted header rejected the minimum allowed Argon2id parameters: %v", err)
	}
	for _, test := range []struct {
		name   string
		offset int
		value  uint32
	}{
		{name: "memory below minimum", offset: 21, value: 8191},
		{name: "memory above maximum", offset: 21, value: 65537},
		{name: "iterations below minimum", offset: 25, value: 0},
		{name: "iterations above maximum", offset: 25, value: 4},
		{name: "parallelism below minimum", offset: 29, value: 0},
		{name: "parallelism above maximum", offset: 29, value: 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := append([]byte(nil), archive...)
			binary.BigEndian.PutUint32(invalid[test.offset:test.offset+4], test.value)
			if _, err := parseEncryptedArchiveHeader(invalid); err == nil {
				t.Fatalf("encrypted header accepted %s", test.name)
			}
		})
	}
	badKeyID := append([]byte(nil), archive...)
	copy(badKeyID[45:53], "not-hex!")
	if _, err := parseEncryptedArchiveHeader(badKeyID); err == nil {
		t.Fatal("encrypted header accepted a non-hex key ID")
	}
	if _, err := encryptArchive([]byte("payload"), "backup password", strings.Repeat("a", 256)); err == nil {
		t.Fatal("encrypted header accepted a base filename longer than 255 bytes")
	}
}

func TestSafeArchivePathRejectsTraversal(t *testing.T) {
	for _, path := range []string{"../secret", "a/../../secret", "/absolute", `a\b`} {
		if _, err := safeArchivePath(path); err == nil {
			t.Errorf("safeArchivePath(%q) accepted traversal", path)
		}
	}
}

func TestIncrementalRestoreCombinesBaseAndChanges(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	serverConfig := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	removedConfig := filepath.Join(configDir, "server.d", "removed.yml")
	if err := os.WriteFile(removedConfig, []byte("obsolete: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := Options{ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: "zipcodes_backup_2026-11-23.tar.gz"}
	basePath, baseManifest, err := Create(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(removedConfig); err != nil {
		t.Fatal(err)
	}
	options.Filename = "zipcodes-daily.tar.gz"
	incrementalPath, manifest, err := CreateIncremental(context.Background(), options, filepath.Base(basePath))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Type != "incremental" || len(manifest.Deleted) != 1 || manifest.Deleted[0] != "server.d/removed.yml" {
		t.Fatalf("incremental manifest = %#v", manifest)
	}
	if manifest.BaseSHA256 != baseManifest.Checksum {
		t.Fatalf("incremental base sha256 = %q, want base manifest sha256 %q", manifest.BaseSHA256, baseManifest.Checksum)
	}
	if _, err := Verify(context.Background(), incrementalPath, "", Limits{}); err != nil {
		t.Fatalf("Verify(incremental) = %v", err)
	}
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8082\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(removedConfig, []byte("obsolete: changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), incrementalPath, RestoreOptions{ConfigDir: configDir, DataDir: filepath.Join(root, "data"), Authorization: RestoreAuthorization{RunningAsRoot: true, Confirmed: true}, RestoreAppSecrets: func(map[string]string) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(serverConfig)
	if err != nil || string(contents) != "server:\n  port: 8081\n" {
		t.Fatalf("restored server.yml = %q, %v", contents, err)
	}
	if _, err := os.Stat(removedConfig); !os.IsNotExist(err) {
		t.Fatalf("deleted incremental path still exists: %v", err)
	}
}

func TestIncrementalCapturesMtimeOnlyChanges(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverConfig := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverConfig, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath, _, err := Create(context.Background(), Options{ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: "zipcodes_backup_2026-11-23.tar.gz"})
	if err != nil {
		t.Fatal(err)
	}
	changedTime := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(serverConfig, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	_, manifest, err := CreateIncremental(context.Background(), Options{ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: "zipcodes-daily.tar.gz"}, filepath.Base(basePath))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Files {
		if entry.Path == "server.yml" {
			if entry.Mtime != changedTime.Unix() {
				t.Fatalf("incremental server.yml mtime = %d, want %d", entry.Mtime, changedTime.Unix())
			}
			return
		}
	}
	t.Fatal("incremental omitted a file whose mtime changed while its contents stayed the same")
}

func TestCheckDiskCapacity(t *testing.T) {
	if err := CheckDiskCapacity(199, 20, 90, 100); err == nil {
		t.Fatal("capacity check allowed less than twice the prior backup")
	}
	if err := CheckDiskCapacity(200, 91, 90, 100); err == nil {
		t.Fatal("capacity check allowed usage above threshold")
	}
	if err := CheckDiskCapacity(200, 90, 90, 100); err != nil {
		t.Fatalf("capacity check rejected available space: %v", err)
	}
}

func TestExternalTLSFilesAreRestoredAndConfigured(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	externalDir := filepath.Join(root, "external")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(externalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(externalDir, "certificate.pem")
	keyPath := filepath.Join(externalDir, "private.pem")
	if err := os.WriteFile(certPath, []byte("certificate bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("private key bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	serverYAML := "server:\n  ssl:\n    cert: " + certPath + "\n    key: " + keyPath + "\n"
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(serverYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	filename, _, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir,
		TLSFiles: map[string]string{"server_ssl_cert": certPath, "server_ssl_key": keyPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	restoredConfig := filepath.Join(root, "restored-config")
	if _, err := Restore(context.Background(), filename, RestoreOptions{
		ConfigDir: restoredConfig, DataDir: filepath.Join(root, "restored-data"),
		Authorization:     RestoreAuthorization{DatabaseEmpty: true},
		RestoreAppSecrets: func(map[string]string) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
	restoredYAML, err := os.ReadFile(filepath.Join(restoredConfig, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	restoredCert := filepath.Join(restoredConfig, "ssl", "external-cert-certificate.pem")
	restoredKey := filepath.Join(restoredConfig, "ssl", "external-key-private.pem")
	if !strings.Contains(string(restoredYAML), restoredCert) || !strings.Contains(string(restoredYAML), restoredKey) {
		t.Fatalf("restored server.yml does not reference restored TLS files: %s", restoredYAML)
	}
	if _, err := os.Stat(restoredKey); err != nil {
		t.Fatalf("restored private key missing: %v", err)
	}
}

func TestSyslogTLSFilesAreBackedUpOnlyFromConfigSSL(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ca.pem", "client.pem", "client.key"} {
		if err := os.WriteFile(filepath.Join(sslDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	options := Options{
		ProjectName: "zipcodes", ConfigDir: configDir,
		TLSFiles: map[string]string{
			"syslog_tls_ca":   filepath.Join(sslDir, "ca.pem"),
			"syslog_tls_cert": filepath.Join(sslDir, "client.pem"),
			"syslog_tls_key":  filepath.Join(sslDir, "client.key"),
		},
		Limits: normalizedLimits(Limits{}), fileMtimes: make(map[string]int64),
	}
	files, err := collectFiles(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ssl/ca.pem", "ssl/client.pem", "ssl/client.key"} {
		if _, ok := files[name]; !ok {
			t.Errorf("backup omitted syslog TLS file %q", name)
		}
	}
	options.TLSFiles["syslog_tls_ca"] = filepath.Join(root, "outside.pem")
	if _, err := collectFiles(context.Background(), options); err == nil {
		t.Fatal("accepted syslog TLS source outside config_dir/ssl")
	}
	options.TLSFiles["syslog_tls_ca"] = filepath.Join(sslDir, "ca.pem")
	if err := os.Chmod(filepath.Join(sslDir, "client.key"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := collectFiles(context.Background(), options); err == nil {
		t.Fatal("accepted syslog TLS client key without mode 0600")
	}
}

func TestCreateDailyUsesOneSnapshotForFullAndIncremental(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverConfig := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseOptions := Options{ProjectName: "zipcodes", AppVersion: "1.2.3", BackupDir: backupDir, ConfigDir: configDir}
	first, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10,
		DiskThreshold: 90, Now: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC),
		Retention: RetentionPolicy{MaxBackups: 10, KeepWeekly: 1},
	})
	if err != nil || first.IncrementalPath != "" {
		t.Fatalf("first scheduled backup = %#v, %v", first, err)
	}
	if err := os.WriteFile(serverConfig, []byte("server:\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10,
		DiskThreshold: 90, PreviousBackupSize: 1,
		Now:       time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC),
		Retention: RetentionPolicy{MaxBackups: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.IncrementalPath == "" {
		t.Fatal("second scheduled run omitted its daily incremental")
	}
	fullManifest, err := Verify(context.Background(), second.FullPath, "", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	incrementalManifest, err := Verify(context.Background(), second.IncrementalPath, "", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !fullManifest.SnapshotAt.Equal(incrementalManifest.SnapshotAt) {
		t.Fatalf("scheduled snapshots differ: full=%s incremental=%s", fullManifest.SnapshotAt, incrementalManifest.SnapshotAt)
	}
}

func TestCreateDailyKeepsPreviousIncrementalWhenNewFullVerificationFails(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseName := "zipcodes_backup_2026-11-28.tar.gz"
	if _, _, err := Create(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: baseName,
	}); err != nil {
		t.Fatal(err)
	}
	dailyPath, _, err := CreateIncremental(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: "zipcodes-daily.tar.gz",
	}, baseName)
	if err != nil {
		t.Fatal(err)
	}
	oldDaily, err := os.ReadFile(dailyPath)
	if err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(root, "server.db")
	if err := os.WriteFile(databasePath, []byte("database changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	checks := 0
	_, err = CreateDaily(context.Background(), DailyOptions{
		Backup: Options{
			ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir,
			DatabasePath: databasePath,
			DatabaseIntegrityCheck: func(context.Context, []byte) error {
				checks++
				if checks == 2 {
					return errors.New("full snapshot integrity failure")
				}
				return nil
			},
		},
		FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90,
		PreviousBackupSize: 1, Now: time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC),
		Retention: RetentionPolicy{MaxBackups: 10},
	})
	if err == nil {
		t.Fatal("daily run unexpectedly succeeded despite full verification failure")
	}
	if checks != 2 {
		t.Fatalf("database integrity checks = %d, want staged incremental and full", checks)
	}
	currentDaily, err := os.ReadFile(dailyPath)
	if err != nil || !bytes.Equal(currentDaily, oldDaily) {
		t.Fatalf("previous daily incremental changed after failed full verification: err=%v", err)
	}
}

func TestCreateDailyStartsNewPairAfterEncryptionPasswordChange(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseOptions := Options{ProjectName: "zipcodes", AppVersion: "1.2.3", BackupDir: backupDir, ConfigDir: configDir, Password: "old password"}
	first, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90,
		Now: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 1, KeepWeekly: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	headerBytes, err := os.ReadFile(first.FullPath)
	if err != nil {
		t.Fatal(err)
	}
	header, err := parseEncryptedArchiveHeader(headerBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(header.KeyID) != 8 || header.BaseBackup != "" {
		t.Fatalf("full backup header = key id %x, base %q", header.KeyID, header.BaseBackup)
	}
	oldPair, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90, PreviousBackupSize: 1,
		Now: time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 1},
	})
	if err != nil || oldPair.IncrementalPath == "" {
		t.Fatalf("create old backup pair = %#v, %v", oldPair, err)
	}

	baseOptions.Password = "new password"
	changed, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90, PreviousBackupSize: 1,
		Now: time.Date(2026, 11, 24, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed.IncrementalPath != "" {
		t.Fatalf("password change created an incremental: %s", changed.IncrementalPath)
	}
	if !strings.Contains(filepath.Base(changed.FullPath), "_2026-11-24_020000") {
		t.Fatalf("password change full does not use a timestamped filename: %s", changed.FullPath)
	}
	if _, err := os.Stat(first.FullPath); err != nil {
		t.Fatalf("old full backup was removed before its old incremental aged out: %v", err)
	}
	oldIncremental := filepath.Join(backupDir, "zipcodes-daily.tar.gz.enc")
	if oldPair.IncrementalPath != oldIncremental {
		t.Fatalf("old incremental path = %s, want %s", oldPair.IncrementalPath, oldIncremental)
	}
	if _, err := Verify(context.Background(), oldIncremental, "old password", Limits{}); err != nil {
		t.Fatalf("old daily incremental was not retained with its base: %v", err)
	}
	if _, err := Verify(context.Background(), changed.FullPath, "new password", Limits{}); err != nil {
		t.Fatalf("new full backup does not verify: %v", err)
	}
	next, err := CreateDaily(context.Background(), DailyOptions{
		Backup: baseOptions, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90, PreviousBackupSize: 1,
		Now: time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 1},
	})
	if err != nil {
		t.Fatalf("daily backup after password change: %v", err)
	}
	if next.IncrementalPath == "" {
		t.Fatal("daily backup after password change did not create an incremental")
	}
	incrementalManifest, err := Verify(context.Background(), next.IncrementalPath, "new password", Limits{})
	if err != nil || incrementalManifest.BaseBackup != filepath.Base(changed.FullPath) {
		t.Fatalf("new incremental base = %q, err = %v; want %q", incrementalManifest.BaseBackup, err, filepath.Base(changed.FullPath))
	}
	incrementalBytes, err := os.ReadFile(next.IncrementalPath)
	if err != nil {
		t.Fatal(err)
	}
	incrementalHeader, err := parseEncryptedArchiveHeader(incrementalBytes)
	if err != nil || incrementalHeader.BaseBackup != filepath.Base(changed.FullPath) {
		t.Fatalf("incremental header base = %q, err = %v; want %q", incrementalHeader.BaseBackup, err, filepath.Base(changed.FullPath))
	}
	if _, err := os.Stat(first.FullPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old full backup should age out after its incremental is replaced, stat error = %v", err)
	}
}

func TestCreateDailyStartsNewPairWhenEncryptionIsEnabled(t *testing.T) {
	root := backupTestDir(t)
	configDir := filepath.Join(root, "config")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := Options{ProjectName: "zipcodes", AppVersion: "1.2.3", BackupDir: backupDir, ConfigDir: configDir}
	first, err := CreateDaily(context.Background(), DailyOptions{
		Backup: options, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90,
		Now: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 10, KeepWeekly: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	options.Password = "new password"
	changed, err := CreateDaily(context.Background(), DailyOptions{
		Backup: options, FreeBytes: 1 << 20, DiskUsedPercent: 10, DiskThreshold: 90, PreviousBackupSize: 1,
		Now: time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC), Retention: RetentionPolicy{MaxBackups: 10, KeepWeekly: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed.IncrementalPath != "" || !strings.Contains(filepath.Base(changed.FullPath), "_2026-11-23_020000") {
		t.Fatalf("enabling encryption did not start a timestamped full-only pair: %#v", changed)
	}
	if _, err := os.Stat(first.FullPath); err != nil {
		t.Fatalf("previous unencrypted full was not retained: %v", err)
	}
}
