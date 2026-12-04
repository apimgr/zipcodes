package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/backup"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/notifications"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/svcmgr"
	"golang.org/x/term"
)

var backupScheduleMu sync.Mutex

func resolveBackupDir(dataDir string) string {
	if configured := strings.TrimSpace(os.Getenv("BACKUP_DIR")); configured != "" {
		return configured
	}
	if paths.IsContainer() {
		return filepath.Join("/data", "backups", paths.ProjectName)
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		if paths.IsSystemMode() {
			candidates = append(candidates, filepath.Join(string(filepath.Separator), "Library", "Backups", paths.OrgName, paths.ProjectName))
		} else {
			home, _ := os.UserHomeDir()
			candidates = append(candidates,
				filepath.Join(string(filepath.Separator), "Library", "Backups", paths.OrgName, paths.ProjectName),
				filepath.Join(home, "Library", "Backups", paths.OrgName, paths.ProjectName))
		}
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if paths.IsSystemMode() {
			base = os.Getenv("PROGRAMDATA")
			candidates = append(candidates, filepath.Join(base, "Backups", paths.OrgName, paths.ProjectName))
		} else {
			candidates = append(candidates,
				filepath.Join(os.Getenv("PROGRAMDATA"), "Backups", paths.OrgName, paths.ProjectName),
				filepath.Join(base, "Backups", paths.OrgName, paths.ProjectName))
		}
	case "freebsd", "openbsd", "netbsd":
		if paths.IsSystemMode() {
			candidates = append(candidates, filepath.Join("/var", "backups", paths.OrgName, paths.ProjectName))
		} else {
			home, _ := os.UserHomeDir()
			candidates = append(candidates,
				filepath.Join("/var", "backups", paths.OrgName, paths.ProjectName),
				filepath.Join(home, ".local", "share", "Backups", paths.OrgName, paths.ProjectName))
		}
	default:
		if paths.IsSystemMode() {
			candidates = append(candidates, filepath.Join(string(filepath.Separator), "mnt", "Backups", paths.OrgName, paths.ProjectName))
		} else {
			home, _ := os.UserHomeDir()
			candidates = append(candidates,
				filepath.Join(string(filepath.Separator), "mnt", "Backups", paths.OrgName, paths.ProjectName),
				filepath.Join(home, ".local", "share", "Backups", paths.OrgName, paths.ProjectName))
		}
	}
	for _, preferred := range candidates {
		if preferred == "" {
			continue
		}
		if err := os.MkdirAll(preferred, 0o700); err == nil {
			if err := os.Chmod(preferred, 0o700); err == nil {
				return preferred
			}
		}
	}
	return filepath.Join(dataDir, "backup")
}

func handleBackupMaintenance(command string, arguments []string, configDir, dataDir, backupDir string, includeSSL, includeData bool, languages ...string) (returnErr error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if err := validateBackupArguments(command, arguments, language); err != nil {
		return err
	}
	defer func() {
		if returnErr != nil {
			returnErr = localizedBackupOperationError(language, returnErr)
		}
	}()
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
		if configDir == "" {
			configDir = paths.GetConfigDir("zipcodes")
		}
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
		if dataDir == "" {
			dataDir = paths.GetDataDir("zipcodes")
		}
	}
	if backupDir == "" {
		backupDir = resolveBackupDir(dataDir)
	}
	var err error
	configDir, err = filepath.Abs(configDir)
	if err != nil {
		return fmt.Errorf("resolve config directory: %w", err)
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("resolve data directory: %w", err)
	}
	backupDir, err = filepath.Abs(backupDir)
	if err != nil {
		return fmt.Errorf("resolve backup directory: %w", err)
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	cfg, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	db, dbPath, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	defer func() { _ = db.Close() }()
	remoteDatabase := db.IsRemote()
	remoteWasEmpty := false
	if command == "restore" {
		remoteWasEmpty, err = db.IsEmpty(context.Background())
		if err != nil {
			return fmt.Errorf("check database before restore: %w", err)
		}
	} else {
		projectSecrets, secretErr := db.InitializeProjectSecrets()
		if secretErr != nil {
			return fmt.Errorf("load project secrets: %w", secretErr)
		}
		releaseRecovery, lockErr := projectsecurity.LockProjectPGP(filepath.Join(configDir, "security"))
		if lockErr != nil {
			return lockErr
		}
		recoveryErr := recoverProjectPGPRotation(context.Background(), cfg, filepath.Join(configDir, "security"), db, projectSecrets["installation_secret"])
		releaseRecovery()
		if recoveryErr != nil {
			return fmt.Errorf("recover project PGP state before backup operation: %w", recoveryErr)
		}
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	if err := os.Chmod(backupDir, 0o700); err != nil {
		return fmt.Errorf("secure backup directory: %w", err)
	}
	limits, err := backupLimits(cfg.Server.Restore)
	if err != nil {
		return err
	}
	password := cfg.Secrets.Server.Backup.EncryptionPassword
	options, err := backupOptions(cfg, db, configDir, dataDir, backupDir, dbPath, password, includeSSL, includeData, limits, "cli")
	if err != nil {
		return fmt.Errorf("export application secrets for backup: %w", err)
	}

	switch command {
	case "backup":
		if len(arguments) > 0 && arguments[0] == "test" {
			return runBackupTest(context.Background(), arguments[1:], backupDir, limits, backupAudit(db, "cli"), language)
		}
		if password == "" {
			fmt.Println(i18n.T(language, "cli.backup_encryption_warning", nil))
		}
		if len(arguments) == 1 {
			filename, directory := filepath.Base(arguments[0]), filepath.Dir(arguments[0])
			if filepath.IsAbs(arguments[0]) {
				backupDir = directory
				options.BackupDir = directory
			}
			extension := ".tar.gz"
			if password != "" {
				extension += ".enc"
			}
			if !strings.HasSuffix(filename, extension) {
				filename += extension
			}
			options.Filename = filename
		}
		if err := checkBackupCapacity(backupDir, cfg.Server.Maintenance.Cleanup.DiskThreshold); err != nil {
			return err
		}
		releasePGP, err := projectsecurity.LockProjectPGP(filepath.Join(configDir, "security"))
		if err != nil {
			return err
		}
		path, _, err := backup.Create(context.Background(), options)
		releasePGP()
		if err != nil {
			return err
		}
		if _, err := backup.ApplyRetention(context.Background(), retentionPolicy(cfg, backupDir, password, backupAudit(db, "cli"), time.Now())); err != nil {
			return fmt.Errorf("backup created but retention cleanup failed: %w", err)
		}
		fmt.Println(i18n.T(language, "cli.backup_verified", map[string]any{"path": path}))
		return nil
	case "restore":
		filename := ""
		if len(arguments) == 1 {
			filename = arguments[0]
			if !filepath.IsAbs(filename) {
				filename = filepath.Join(backupDir, filename)
			}
		} else {
			latest, err := backup.LatestFullFilename(backupDir, paths.ProjectName)
			if err != nil {
				return err
			}
			if latest == "" {
				return errors.New(i18n.T(language, "cli.restore_no_full_backup", nil))
			}
			filename = filepath.Join(backupDir, latest)
		}
		empty := remoteWasEmpty
		userInfo, err := user.Current()
		if err != nil {
			return fmt.Errorf("identify restore operator: %w", err)
		}
		isRoot := userInfo.Uid == "0" || userInfo.Username == "root"
		isServiceUser := userInfo.Username == paths.ProjectName
		authorized := backup.RestoreAuthorization{DatabaseEmpty: empty, RunningAsRoot: isRoot, RunningAsService: isServiceUser}
		if isRoot && !empty {
			confirmed, err := confirmRestore(language)
			if err != nil {
				return err
			}
			authorized.Confirmed = confirmed
		}
		if isServiceUser && !empty {
			token, err := promptSecret(i18n.T(language, "cli.backup_restore_token_prompt", nil))
			if err != nil {
				return err
			}
			authorized.OperatorTokenOK = !cfg.Secrets.Unavailable && !cfg.Secrets.InvalidToken && config.ValidOperatorToken(cfg.Secrets.Server.Token) && subtle.ConstantTimeCompare([]byte(token), []byte(cfg.Secrets.Server.Token)) == 1
			if !authorized.OperatorTokenOK {
				return errors.New("invalid operator token")
			}
		}
		releasePGP, err := projectsecurity.LockProjectPGP(filepath.Join(configDir, "security"))
		if err != nil {
			return err
		}
		defer releasePGP()
		dbPathForRestore := dbPath
		if dbPathForRestore == ":memory:" {
			return errors.New("restore requires a file-backed database")
		}
		archivePassword, archivePasswordPrompt := restoreArchivePasswordInputs(language, os.LookupEnv, promptSecret)
		newBackupPasswordEnv := strings.ToUpper(paths.ProjectName) + "_BACKUP_PASSWORD_NEW"
		newBackupPassword, hasNewBackupPassword := os.LookupEnv(newBackupPasswordEnv)
		var newBackupPasswordPrompt func() (string, error)
		if !hasNewBackupPassword {
			newBackupPasswordPrompt = func() (string, error) {
				password, err := promptSecret(i18n.T(language, "cli.backup_new_password_prompt", nil))
				if err != nil {
					return "", err
				}
				confirmation, err := promptSecret(i18n.T(language, "cli.backup_new_password_confirm_prompt", nil))
				if err != nil {
					return "", err
				}
				if subtle.ConstantTimeCompare([]byte(password), []byte(confirmation)) != 1 {
					return "", errors.New(i18n.T(language, "cli.backup_new_password_mismatch", nil))
				}
				return password, nil
			}
		}
		if err := db.Close(); err != nil {
			return fmt.Errorf("close database before restore: %w", err)
		}
		tempRoot, err := projectTempRoot()
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(tempRoot) }()
		_, err = backup.Restore(context.Background(), filename, backup.RestoreOptions{
			ConfigDir:    configDir,
			DataDir:      dataDir,
			DatabasePath: dbPathForRestore,
			AppVersion:   RuntimeVersion,
			Password:                archivePassword,
			PasswordPrompt:          archivePasswordPrompt,
			NewBackupPassword:       newBackupPassword,
			NewBackupPasswordPrompt: newBackupPasswordPrompt,
			Authorization:           authorized,
			RemoteDatabase:          remoteDatabase,
			SeedRemoteDatabaseIfEmpty: func(ctx context.Context, contents []byte) error {
				if !remoteWasEmpty {
					return nil
				}
				seedPath := filepath.Join(tempRoot, "remote-seed.db")
				if err := os.WriteFile(seedPath, contents, 0o600); err != nil {
					return fmt.Errorf("write remote seed snapshot: %w", err)
				}
				seedDB, _, err := openMaintenanceDatabase(cfg, dataDir)
				if err != nil {
					return err
				}
				defer func() { _ = seedDB.Close() }()
				return seedDB.SeedRemoteDatabaseFromSQLite(ctx, seedPath)
			},
			RestoreAppSecrets: func(secrets map[string]string) error {
				if !shouldRestoreBackupAppSecrets(remoteDatabase, false) {
					return nil
				}
				restoredDB, _, err := openMaintenanceDatabase(cfg, dataDir)
				if err != nil {
					return err
				}
				defer func() { _ = restoredDB.Close() }()
				if remoteDatabase {
					current, err := restoredDB.ExportAppSecrets()
					if err != nil {
						return fmt.Errorf("check remote application secrets before restore: %w", err)
					}
					if !shouldRestoreBackupAppSecrets(true, len(current) > 0) {
						return nil
					}
				}
				return restoredDB.ReplaceAppSecrets(secrets)
			},
			RemoteKeyMaterialCheck: func(ctx context.Context, archiveFiles map[string][]byte, archivedSecrets map[string]string) (bool, string, error) {
				if !remoteDatabase || remoteWasEmpty {
					return true, "", nil
				}
				liveDB, _, err := openMaintenanceDatabase(cfg, dataDir)
				if err != nil {
					return false, "", fmt.Errorf("open live remote database for key-material comparison: %w", err)
				}
				defer func() { _ = liveDB.Close() }()
				liveSecrets, err := liveDB.ExportAppSecrets()
				if err != nil {
					return false, "", fmt.Errorf("read live remote application secrets: %w", err)
				}
				if len(liveSecrets) == 0 {
					return true, "", nil
				}
				return compareRemoteRestoreKeyMaterial(archiveFiles, archivedSecrets, liveSecrets, filepath.Join(configDir, "security"))
			},
			Warning: func(message string) { log.Print(message) },
			DatabaseIntegrityCheck: func(ctx context.Context, contents []byte) error {
				return database.ValidateSQLiteSnapshot(ctx, contents, tempRoot)
			},
			Audit:  backupAuditAfterRestore(cfg, dataDir),
			Limits: limits,
		})
		if err != nil {
			return err
		}
		restoredConfig, configErr := config.LoadFile(filepath.Join(configDir, "server.yml"))
		if configErr != nil {
			log.Printf("Warning: restored PGP key publication will retry after restart: could not load restored configuration: %v", configErr)
		} else if _, keyErr := os.Stat(filepath.Join(configDir, "security", "pgp.pub.asc")); keyErr == nil {
			restoredDB, _, dbErr := openMaintenanceDatabase(restoredConfig, dataDir)
			if dbErr != nil {
				log.Printf("Warning: restored PGP key publication will retry after restart: could not open restored database: %v", dbErr)
			} else {
				if publishErr := publishProjectKeyservers(context.Background(), restoredConfig, filepath.Join(configDir, "security"), restoredDB); publishErr != nil {
					log.Printf("Warning: restored PGP key publication will retry when due: %v", publishErr)
				}
				_ = restoredDB.Close()
			}
		} else if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
			log.Printf("Warning: restored PGP key publication will retry after restart: could not inspect restored key: %v", keyErr)
		}
		fmt.Println(i18n.T(language, "cli.backup_restore_complete", nil))
		if guidance := restoreStartGuidance(language, empty); guidance != "" {
			fmt.Println(guidance)
		}
		return nil
	}
	return nil
}

func restoreArchivePasswordInputs(language string, lookupEnv func(string) (string, bool), promptSecret func(string) (string, error)) (string, func() (string, error)) {
	name := strings.ToUpper(paths.ProjectName) + "_BACKUP_PASSWORD"
	if password, ok := lookupEnv(name); ok {
		return password, nil
	}
	return "", func() (string, error) {
		return promptSecret(i18n.T(language, "cli.backup_password_prompt", nil))
	}
}

func restoreStartGuidance(language string, newServer bool) string {
	if !newServer {
		return ""
	}
	command, supported := svcmgr.SuggestedStartCommand()
	if !supported {
		return i18n.T(language, "cli.backup_restore_no_service_manager", nil)
	}
	return i18n.T(language, "cli.backup_restore_start_command", map[string]any{"command": command})
}

func validateBackupArguments(command string, arguments []string, language string) error {
	switch command {
	case "backup":
		if len(arguments) > 0 && arguments[0] == "test" {
			return nil
		}
		if len(arguments) > 1 {
			return errors.New(i18n.T(language, "cli.backup_too_many_filenames", nil))
		}
		if len(arguments) == 1 && !filepath.IsAbs(arguments[0]) && filepath.Dir(arguments[0]) != "." {
			return errors.New(i18n.T(language, "cli.backup_relative_path", nil))
		}
	case "restore":
		if len(arguments) > 1 {
			return errors.New(i18n.T(language, "cli.restore_too_many_filenames", nil))
		}
	default:
		return errors.New(i18n.T(language, "cli.backup_unknown_command", map[string]any{"command": command}))
	}
	return nil
}

func shouldRestoreBackupAppSecrets(remoteDatabase, hasCurrentSecrets bool) bool {
	return !remoteDatabase || !hasCurrentSecrets
}

func compareRemoteRestoreKeyMaterial(archiveFiles map[string][]byte, archiveSecrets, liveSecrets map[string]string, liveSecurityDir string) (bool, string, error) {
	archiveInstallation, err := decodeBackupInstallationSecret(archiveSecrets["installation_secret"])
	if err != nil {
		return false, "", fmt.Errorf("decode archived installation secret: %w", err)
	}
	liveInstallation, err := decodeBackupInstallationSecret(liveSecrets["installation_secret"])
	if err != nil {
		return false, "", fmt.Errorf("decode live installation secret: %w", err)
	}
	if subtle.ConstantTimeCompare(archiveInstallation, liveInstallation) != 1 {
		return false, "archived installation_secret differs from the live remote value", nil
	}
	archiveMetadata, archiveHasMetadata, err := decodeBackupPGPMetadata(archiveSecrets["pgp.metadata"])
	if err != nil {
		return false, "", fmt.Errorf("decode archived PGP metadata: %w", err)
	}
	liveMetadata, liveHasMetadata, err := decodeBackupPGPMetadata(liveSecrets["pgp.metadata"])
	if err != nil {
		return false, "", fmt.Errorf("decode live PGP metadata: %w", err)
	}
	archivePrivate, archiveHasPrivate := archiveFiles["security/pgp.priv.asc.enc"]
	archivePublic, archiveHasPublic := archiveFiles["security/pgp.pub.asc"]
	livePrivate, privateErr := os.ReadFile(filepath.Join(liveSecurityDir, "pgp.priv.asc.enc"))
	livePublic, publicErr := os.ReadFile(filepath.Join(liveSecurityDir, "pgp.pub.asc"))
	liveHasPrivate, liveHasPublic := privateErr == nil, publicErr == nil
	if (archiveHasPrivate || archiveHasPublic) != archiveHasMetadata || (liveHasPrivate || liveHasPublic) != liveHasMetadata {
		return false, "archived and live PGP key material is incomplete or differs", nil
	}
	if archiveHasMetadata != liveHasMetadata {
		return false, "archived and live PGP fingerprints differ", nil
	}
	if !archiveHasMetadata {
		if archiveHasPrivate || archiveHasPublic || liveHasPrivate || liveHasPublic {
			return false, "archived and live PGP key material is incomplete", nil
		}
		return true, "", nil
	}
	if !archiveHasPrivate || !archiveHasPublic || !liveHasPrivate || !liveHasPublic {
		return false, "archived and live PGP key material is incomplete", nil
	}
	archiveFingerprint, err := projectsecurity.VerifyProjectKeyPair(archiveInstallation, archivePrivate, archivePublic)
	if err != nil {
		return false, "", fmt.Errorf("verify archived PGP keypair: %w", err)
	}
	liveFingerprint, err := projectsecurity.VerifyProjectKeyPair(liveInstallation, livePrivate, livePublic)
	if err != nil {
		return false, "live PGP keypair could not be verified", nil
	}
	if archiveFingerprint != archiveMetadata.Fingerprint || liveFingerprint != liveMetadata.Fingerprint || archiveFingerprint != liveFingerprint {
		return false, "archived PGP fingerprint differs from the live remote value", nil
	}
	return true, "", nil
}

func decodeBackupInstallationSecret(value string) ([]byte, error) {
	secret, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(secret) != 32 {
		return nil, errors.New("installation_secret is missing or invalid")
	}
	return secret, nil
}

func decodeBackupPGPMetadata(value string) (projectPGPMetadata, bool, error) {
	if value == "" {
		return projectPGPMetadata{}, false, nil
	}
	encoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return projectPGPMetadata{}, false, err
	}
	var metadata projectPGPMetadata
	if err := json.Unmarshal(encoded, &metadata); err != nil || metadata.Fingerprint == "" {
		return projectPGPMetadata{}, false, errors.New("PGP metadata is invalid")
	}
	return metadata, true, nil
}

func backupOptions(cfg *config.ServerConfig, db *database.DB, configDir, dataDir, backupDir, dbPath, password string, includeSSL, includeData bool, limits backup.Limits, auditSource string) (backup.Options, error) {
	if db == nil {
		return backup.Options{}, errors.New("database is required to export application secrets")
	}
	appSecrets, err := db.ExportAppSecrets()
	if err != nil {
		return backup.Options{}, err
	}
	resolveReference := func(path string) string {
		if strings.TrimSpace(path) == "" || filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(configDir, path)
	}
	options := backup.Options{
		ProjectName:            paths.ProjectName,
		AppVersion:             RuntimeVersion,
		BackupDir:              backupDir,
		ConfigDir:              configDir,
		DataDir:                dataDir,
		DatabasePath:           dbPath,
		AppSecrets:             appSecrets,
		DatabaseIntegrityCheck: validateBackupDatabaseSnapshot,
		TLSFiles: map[string]string{
			"server_ssl_cert": resolveReference(cfg.Server.SSL.Cert),
			"server_ssl_key":  resolveReference(cfg.Server.SSL.Key),
			"syslog_tls_ca":   resolveReference(cfg.Server.Logs.Remote.Syslog.TLS.CAFile),
			"syslog_tls_cert": resolveReference(cfg.Server.Logs.Remote.Syslog.TLS.ClientCertFile),
			"syslog_tls_key":  resolveReference(cfg.Server.Logs.Remote.Syslog.TLS.ClientKeyFile),
		},
		Audit:             backupAudit(db, auditSource),
		ComplianceEnabled: complianceEnabled(cfg.Server.Compliance),
		Password:          password,
		CreatedBy:         "operator",
		Limits:            limits,
		IncludeSSL:        includeSSL,
		IncludeData:       includeData,
		Info:              func(message string) { log.Print(message) },
		Warning:           func(message string) { log.Printf("WARNING: %s", message) },
	}
	if db.IsRemote() {
		options.RemoteDatabase = true
		options.DatabaseDriver = "libsql"
		if db.CachePath() == "" {
			options.DatabasePath = ""
		} else {
			options.DatabasePath = db.CachePath()
			options.DatabaseSnapshot = db.SnapshotCacheTo
		}
	} else {
		options.DatabaseSnapshot = db.SnapshotTo
	}
	return options, nil
}

func backupLimits(cfg config.RestoreConfig) (backup.Limits, error) {
	maxArchive, err := config.ParseSize(cfg.MaxArchiveSize)
	if err != nil {
		return backup.Limits{}, fmt.Errorf("invalid server.restore.max_archive_size: %w", err)
	}
	maxExpanded, err := config.ParseSize(cfg.MaxExpandedSize)
	if err != nil {
		return backup.Limits{}, fmt.Errorf("invalid server.restore.max_expanded_size: %w", err)
	}
	return backup.Limits{MaxArchiveSize: maxArchive, MaxExpandedSize: maxExpanded, MaxFiles: cfg.MaxFiles, MaxPathLength: cfg.MaxPathLength}, nil
}

func validateBackupDatabaseSnapshot(ctx context.Context, contents []byte) error {
	tempRoot, err := projectTempRoot()
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tempRoot) }()
	return database.ValidateSQLiteSnapshot(ctx, contents, tempRoot)
}

func backupAudit(db *database.DB, source string) func(backup.AuditEvent) {
	return func(event backup.AuditEvent) {
		details := map[string]any{"filename": event.Filename, "size_bytes": event.SizeBytes, "encrypted": event.Encrypted, "verified": event.Verified, "error": event.Error, "deleted": event.Deleted, "reason": event.Reason}
		actorIP := ""
		if err := db.RecordAuditEventFromSource("backup", event.Action, source, actorIP, "backup", event.Filename, details, event.Action != "backup.failed" && event.Action != "backup.verification_failed"); err != nil {
			log.Printf("Warning: could not write backup audit event: %v", err)
		}
	}
}

func backupAuditAfterRestore(cfg *config.ServerConfig, dataDir string) func(backup.AuditEvent) {
	return func(event backup.AuditEvent) {
		db, _, err := openMaintenanceDatabase(cfg, dataDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(cfg.Lang, "cli.backup_audit_open_warning", map[string]any{"error": err}))
			return
		}
		defer func() { _ = db.Close() }()
		if err := db.RecordAuditEventFromSource("backup", event.Action, "cli", "", "backup", event.Filename, map[string]any{"filename": event.Filename, "encrypted": event.Encrypted, "verified": event.Verified}, true); err != nil {
			log.Printf("Warning: could not write restore audit event: %v", err)
		}
	}
}

func retentionPolicy(cfg *config.ServerConfig, directory, password string, audit func(backup.AuditEvent), now time.Time) backup.RetentionPolicy {
	maxSize := int64(0)
	value := strings.TrimSpace(cfg.Server.Backup.Retention.MaxTotalSize)
	if strings.HasSuffix(value, "%") {
		if percent, err := strconv.ParseInt(strings.TrimSuffix(value, "%"), 10, 64); err == nil && percent > 0 {
			if stats, err := backup.ReadVolumeStats(directory); err == nil {
				maxSize = stats.TotalBytes * percent / 100
			}
		}
	} else if size, err := config.ParseSize(value); err == nil {
		maxSize = size
	}
	return backup.RetentionPolicy{ProjectName: paths.ProjectName, Directory: directory, MaxBackups: cfg.Server.Backup.Retention.MaxBackups, KeepWeekly: cfg.Server.Backup.Retention.KeepWeekly, KeepMonthly: cfg.Server.Backup.Retention.KeepMonthly, KeepYearly: cfg.Server.Backup.Retention.KeepYearly, MaxTotalSize: maxSize, Password: password, Now: now, Audit: audit}
}

func checkBackupCapacity(directory string, threshold int) error {
	if threshold == 0 {
		threshold = int(backup.DefaultDiskThresholdPercent)
	}
	latest, err := backup.LatestFullFilename(directory, paths.ProjectName)
	if err != nil {
		return err
	}
	var previousSize int64
	if latest != "" {
		if info, err := os.Stat(filepath.Join(directory, latest)); err == nil {
			previousSize = info.Size()
		}
	}
	_, err = backup.CheckVolumeCapacity(directory, previousSize, int64(threshold))
	return err
}

func runBackupTest(ctx context.Context, arguments []string, backupDir string, limits backup.Limits, audit func(backup.AuditEvent), languages ...string) error {
	return runBackupTestWithPrompt(ctx, arguments, backupDir, limits, audit, promptSecret, os.LookupEnv, languages...)
}

func runBackupTestWithPrompt(ctx context.Context, arguments []string, backupDir string, limits backup.Limits, audit func(backup.AuditEvent), prompt func(string) (string, error), lookupEnv func(string) (string, bool), languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(arguments) > 1 {
		return errors.New("backup test accepts at most one filename")
	}
	filenames := make([]string, 0, 3)
	if len(arguments) == 1 {
		filename := arguments[0]
		if !filepath.IsAbs(filename) {
			filename = filepath.Join(backupDir, filename)
		}
		filenames = append(filenames, filename)
	} else {
		latest, err := backup.LatestFullFilename(backupDir, paths.ProjectName)
		if err != nil {
			return err
		}
		if latest == "" {
			return errors.New("no full backup was found")
		}
		filenames = append(filenames, filepath.Join(backupDir, latest))
		for _, name := range []string{
			paths.ProjectName + "-daily.tar.gz",
			paths.ProjectName + "-daily.tar.gz.enc",
			paths.ProjectName + "-hourly.tar.gz",
			paths.ProjectName + "-hourly.tar.gz.enc",
		} {
			filename := filepath.Join(backupDir, name)
			info, err := os.Lstat(filename)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("inspect incremental backup %s: %w", name, err)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("incremental backup %s is not a regular file", name)
			}
			filenames = append(filenames, filename)
		}
	}
	var failures []error
	passwordEnv := strings.ToUpper(paths.ProjectName) + "_BACKUP_PASSWORD"
	setPassword, passwordSet := lookupEnv(passwordEnv)
	if !passwordSet {
		for _, filename := range filenames {
			if strings.HasSuffix(filename, ".enc") {
				var promptErr error
				setPassword, promptErr = prompt(i18n.T(language, "cli.backup_password_for_prompt", nil))
				if promptErr != nil {
					passwordSet = false
					setPassword = ""
					passwordErr := fmt.Errorf("read backup password: %w", promptErr)
					for _, selected := range filenames {
						if !strings.HasSuffix(selected, ".enc") {
							continue
						}
						failures = append(failures, fmt.Errorf("%s: %w", filepath.Base(selected), passwordErr))
						fmt.Println(i18n.T(language, "cli.backup_verification_failed", map[string]any{"filename": filepath.Base(selected), "error": passwordErr}))
					}
					break
				}
				passwordSet = true
				break
			}
		}
	}
	for _, filename := range filenames {
		password := ""
		if strings.HasSuffix(filename, ".enc") {
			if !passwordSet {
				continue
			}
			password = setPassword
		}
		tempRoot, err := projectTempRoot()
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", filepath.Base(filename), err))
			fmt.Println(i18n.T(language, "cli.backup_verification_failed", map[string]any{"filename": filepath.Base(filename), "error": err}))
			continue
		}
		results, verifyErr := backup.VerifyBackupSet(ctx, backup.BackupTestOptions{
			Directory: filepath.Dir(filename), ProjectName: paths.ProjectName, Filename: filepath.Base(filename), Password: password,
			TempRoot: tempRoot, Limits: limits, DatabaseIntegrityCheck: validateBackupDatabaseSnapshot,
		})
		cleanupErr := os.RemoveAll(tempRoot)
		manifest := backup.Manifest{}
		if len(results) > 0 {
			manifest = results[0].Manifest
		}
		err = verifyErr
		if err == nil && len(results) != 1 {
			err = errors.New("backup verifier returned no result")
		}
		if err == nil {
			err = results[0].Err
		}
		if err == nil && cleanupErr != nil {
			err = fmt.Errorf("remove backup test temporary directory: %w", cleanupErr)
		}
		if err == nil {
			err = reportBackupPGPVerification(ctx, filename, password, limits, manifest, language)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", filepath.Base(filename), err))
			fmt.Println(i18n.T(language, "cli.backup_verification_failed", map[string]any{"filename": filepath.Base(filename), "error": err}))
			if audit != nil {
				audit(backup.AuditEvent{Action: "backup.verification_failed", Filename: filepath.Base(filename), Encrypted: manifest.Encrypted, Error: err.Error()})
			}
			continue
		}
		if audit != nil {
			audit(backup.AuditEvent{Action: "backup.tested", Filename: filepath.Base(filename), Encrypted: manifest.Encrypted, Verified: true})
		}
		fmt.Println(i18n.T(language, "cli.backup_verified", map[string]any{"path": filepath.Base(filename)}))
	}
	return errors.Join(failures...)
}

func reportBackupPGPVerification(ctx context.Context, filename, password string, limits backup.Limits, manifest backup.Manifest, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	hasPrivate, hasPublic, hasDatabase, hasAppSecrets := false, false, false, false
	for _, name := range manifest.Contents {
		switch name {
		case "security/pgp.priv.asc.enc":
			hasPrivate = true
		case "security/pgp.pub.asc":
			hasPublic = true
		case "server.db":
			hasDatabase = true
		case "app_secrets.json":
			hasAppSecrets = true
		}
	}
	if !hasPrivate && !hasPublic {
		fmt.Println(i18n.T(language, "cli.backup_pgp_absent", nil))
		return nil
	}
	if !hasPrivate || !hasPublic || (!hasDatabase && !hasAppSecrets) {
		return errors.New("backup PGP verification requires the encrypted private key, public key, and application secrets (or a local server.db)")
	}
	tempRoot, err := projectTempRoot()
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tempRoot) }()
	configDir, dataDir := filepath.Join(tempRoot, "config"), filepath.Join(tempRoot, "data")
	databasePath := filepath.Join(dataDir, "db", "server.db")
	var appSecrets map[string]string
	newBackupPassword := ""
	if manifest.Encrypted {
		ephemeralPassword := make([]byte, 32)
		if _, err := rand.Read(ephemeralPassword); err != nil {
			return fmt.Errorf("prepare isolated backup verification: %w", err)
		}
		newBackupPassword = base64.RawURLEncoding.EncodeToString(ephemeralPassword)
	}
	if _, err := backup.Restore(ctx, filename, backup.RestoreOptions{
		ConfigDir:         configDir,
		DataDir:           dataDir,
		DatabasePath:      databasePath,
		Password:          password,
		NewBackupPassword: newBackupPassword,
		Authorization:     backup.RestoreAuthorization{RunningAsRoot: true, Confirmed: true},
		DatabaseIntegrityCheck: func(ctx context.Context, contents []byte) error {
			return database.ValidateSQLiteSnapshot(ctx, contents, tempRoot)
		},
		RestoreAppSecrets: func(secrets map[string]string) error {
			appSecrets = secrets
			return nil
		},
		Limits: limits,
	}); err != nil {
		return fmt.Errorf("extract backup for PGP verification: %w", err)
	}
	encodedSecret := ""
	if appSecrets != nil {
		encodedSecret = appSecrets["installation_secret"]
	} else if hasDatabase {
		db, err := database.Initialize(databasePath)
		if err != nil {
			return fmt.Errorf("open backup database for PGP verification: %w", err)
		}
		defer func() { _ = db.Close() }()
		var found bool
		encodedSecret, found, err = db.GetAppSecret("installation_secret")
		if err != nil {
			return fmt.Errorf("read backup installation secret: %w", err)
		}
		if !found {
			return errors.New("backup installation secret is missing")
		}
	} else {
		return errors.New("backup installation secret is missing")
	}
	installationSecret, err := base64.StdEncoding.DecodeString(encodedSecret)
	if err != nil || len(installationSecret) != 32 {
		return errors.New("backup installation secret is invalid")
	}
	securityDir := filepath.Join(configDir, "security")
	encryptedPrivate, err := os.ReadFile(filepath.Join(securityDir, "pgp.priv.asc.enc"))
	if err != nil {
		return fmt.Errorf("read backup encrypted PGP private key: %w", err)
	}
	publicKey, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc"))
	if err != nil {
		return fmt.Errorf("read backup PGP public key: %w", err)
	}
	fingerprint, err := projectsecurity.VerifyProjectKeyPair(installationSecret, encryptedPrivate, publicKey)
	if err != nil {
		return fmt.Errorf("verify backup PGP keypair: %w", err)
	}
	fmt.Println(i18n.T(language, "cli.backup_pgp_verified", map[string]any{"fingerprint": fingerprint}))
	return nil
}

func confirmRestore(languages ...string) (bool, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if _, err := fmt.Fprint(os.Stdout, i18n.T(language, "cli.backup_restore_confirm_prompt", nil)); err != nil {
		return false, err
	}
	reader := bufio.NewReader(os.Stdin)
	answer, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.TrimSpace(answer) == "RESTORE", nil
}

func promptSecret(prompt string) (string, error) {
	if _, err := fmt.Fprint(os.Stdout, prompt); err != nil {
		return "", err
	}
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	if _, writeErr := fmt.Fprintln(os.Stdout); err == nil && writeErr != nil {
		err = writeErr
	}
	if err != nil {
		return "", fmt.Errorf("interactive terminal is required to read the secret: %w", err)
	}
	return strings.TrimSpace(string(value)), nil
}

func projectTempRoot() (string, error) {
	root := filepath.Join(os.TempDir(), paths.OrgName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("create project temporary root: %w", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return "", fmt.Errorf("secure project temporary root: %w", err)
	}
	return os.MkdirTemp(root, paths.ProjectName+"-restore-")
}

func complianceEnabled(compliance config.ComplianceConfig) bool {
	return compliance.GDPR || compliance.CCPA || compliance.HIPAA || compliance.SOC2 || compliance.PCIDSS || compliance.ISO27001 || compliance.FedRAMP || compliance.LGPD || compliance.PIPEDA || compliance.APPI || compliance.PDPA
}

func registerBackupTasks(taskScheduler *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, configDir, dataDir, backupDir, dbPath string, notificationManager *notifications.Manager) {
	notify := func(ctx context.Context, current *config.ServerConfig, template string, values map[string]string, timeout time.Duration) {
		SendOperatorNotificationContext(ctx, notificationManager, current, template, values, timeout)
	}
	registerBackupTasksWithNotifier(taskScheduler, db, cfg, configDir, dataDir, backupDir, dbPath, notify)
}

func registerBackupTasksWithNotifier(taskScheduler *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, configDir, dataDir, backupDir, dbPath string, notify func(context.Context, *config.ServerConfig, string, map[string]string, time.Duration)) {
	registerBackupTask(taskScheduler, db, cfg, "backup_daily", configDir, dataDir, backupDir, dbPath, notify)
	registerBackupTask(taskScheduler, db, cfg, "backup_hourly", configDir, dataDir, backupDir, dbPath, notify)
}

func registerBackupTask(taskScheduler *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, name, configDir, dataDir, backupDir, dbPath string, notify func(context.Context, *config.ServerConfig, string, map[string]string, time.Duration)) {
	taskConfig := cfg.Server.Scheduler.Tasks[name]
	schedule := strings.TrimSpace(taskConfig.Schedule)
	if schedule == "" {
		if name == "backup_hourly" {
			schedule = "@hourly"
		} else {
			schedule = "0 2 * * *"
		}
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	interval := scheduledInterval(schedule)
	nextRun := nextScheduledRun(time.Now(), schedule, location)
	if state, exists, err := db.GetScheduledTask(name); err != nil {
		log.Printf("Warning: could not load %s schedule state: %v", name, err)
	} else if exists && state.Schedule == schedule && state.Enabled == taskConfig.Enabled {
		nextRun = state.NextRun
	}
	if nextRun.Before(time.Now()) {
		window, err := time.ParseDuration(cfg.Server.Scheduler.CatchUpWindow)
		if err != nil || window <= 0 {
			window = time.Hour
		}
		if time.Since(nextRun) > window {
			nextRun = nextScheduledRun(time.Now(), schedule, location)
		}
	}
	if err := db.SaveScheduledTaskWithSchedule(name, schedule, nextRun, taskConfig.Enabled); err != nil {
		log.Printf("Warning: could not persist %s schedule: %v", name, err)
	}
	next := func(after time.Time) time.Time { return nextScheduledRun(after, schedule, location) }
	taskScheduler.AddTaskScheduleContext(name, interval, nextRun, next, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		current := config.Get()
		var taskErr error
		if err := ctx.Err(); err != nil {
			return err
		}
		if !current.Server.Scheduler.Tasks[name].Enabled {
			return nil
		}
		password := current.Secrets.Server.Backup.EncryptionPassword
		limits := mustBackupLimits(current.Server.Restore)
		releasePGP, lockErr := projectsecurity.LockProjectPGPContext(ctx, filepath.Join(configDir, "security"))
		if lockErr != nil {
			taskErr = lockErr
		} else {
			defer releasePGP()
			if _, err := backup.ValidateEncryptionPolicy(password, complianceEnabled(current.Server.Compliance)); err != nil {
				backupAudit(db, "scheduler")(backup.AuditEvent{Action: "backup.failed", Level: "warning", Error: err.Error()})
				taskErr = err
			} else {
				options, optionsErr := backupOptions(current, db, configDir, dataDir, backupDir, dbPath, password, false, false, limits, "scheduler")
				if optionsErr != nil {
					taskErr = optionsErr
				} else if name == "backup_daily" {
					taskErr = runDailyBackup(ctx, options, current, backupDir, password)
				} else {
					taskErr = runHourlyBackup(ctx, options, backupDir, password)
				}
			}
		}
		finished := time.Now()
		if err := db.RecordScheduledTaskRun(name, started, finished, taskErr); err != nil {
			logSchedulerf("WARN could not persist %s task history: %v", name, err)
		}
		if err := db.SaveScheduledTaskWithSchedule(name, schedule, next(finished), current.Server.Scheduler.Tasks[name].Enabled); err != nil {
			logSchedulerf("WARN could not persist %s schedule: %v", name, err)
		}
		if taskErr != nil && current.Server.Notifications.Email.Events.BackupFailed {
			notify(ctx, current, "backup_failed", map[string]string{"filename": "unknown", "error": "Backup operation failed"}, 5*time.Second)
		} else if taskErr == nil && current.Server.Notifications.Email.Events.BackupComplete {
			filename := name
			size := "unknown"
			if latest, _, lookupErr := backup.FindLatestFull(ctx, backupDir, paths.ProjectName, password, limits); lookupErr == nil && latest != "" {
				filename = filepath.Base(latest)
				if info, statErr := os.Stat(filepath.Join(backupDir, latest)); statErr == nil {
					size = strconv.FormatInt(info.Size(), 10) + " bytes"
				}
			}
			notify(ctx, current, "backup_complete", map[string]string{"filename": filename, "size": size}, 5*time.Second)
		}
		return taskErr
	})
	if !taskConfig.Enabled {
		taskScheduler.DisableTask(name)
	}
}

func mustBackupLimits(cfg config.RestoreConfig) backup.Limits {
	limits, err := backupLimits(cfg)
	if err != nil {
		return backup.Limits{}
	}
	return limits
}

func runDailyBackup(ctx context.Context, options backup.Options, cfg *config.ServerConfig, directory, password string) error {
	if err := lockBackupSchedule(ctx); err != nil {
		return err
	}
	defer unlockBackupSchedule()
	if err := ctx.Err(); err != nil {
		return err
	}
	startedAt := time.Now().UTC()
	stats, err := backup.ReadVolumeStats(directory)
	if err != nil {
		return err
	}
	latest, _, err := backup.FindLatestFull(ctx, directory, options.ProjectName, password, options.Limits)
	if err != nil {
		return err
	}
	var previousSize int64
	if latest != "" {
		if info, statErr := os.Stat(filepath.Join(directory, latest)); statErr == nil {
			previousSize = info.Size()
		}
	}
	threshold := int64(cfg.Server.Maintenance.Cleanup.DiskThreshold)
	if threshold < 1 || threshold > 100 {
		threshold = backup.DefaultDiskThresholdPercent
	}
	result, err := backup.CreateDaily(ctx, backup.DailyOptions{
		Backup:             options,
		FreeBytes:          stats.FreeBytes,
		DiskUsedPercent:    stats.UsedPercent,
		DiskThreshold:      threshold,
		PreviousBackupSize: previousSize,
		Retention:          retentionPolicy(cfg, directory, password, options.Audit, startedAt),
		Now:                startedAt,
	})
	if err != nil {
		return err
	}
	log.Printf("DEBUG Scheduler: daily backup verified: %s", filepath.Base(result.FullPath))
	return nil
}

func runHourlyBackup(ctx context.Context, options backup.Options, directory, password string) error {
	if err := lockBackupSchedule(ctx); err != nil {
		return err
	}
	defer unlockBackupSchedule()
	base, _, err := backup.FindLatestFull(ctx, directory, options.ProjectName, password, options.Limits)
	if err != nil {
		return err
	}
	if base == "" {
		return nil
	}
	path, _, err := backup.CreateHourly(ctx, options, base)
	if err != nil {
		return err
	}
	if _, err := backup.ApplyRetention(ctx, retentionPolicy(config.Get(), directory, password, options.Audit, time.Now())); err != nil {
		return fmt.Errorf("hourly backup created but retention cleanup failed: %w", err)
	}
	log.Printf("DEBUG Scheduler: hourly backup verified: %s", filepath.Base(path))
	return nil
}

func lockBackupSchedule(ctx context.Context) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if backupScheduleMu.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func unlockBackupSchedule() {
	backupScheduleMu.Unlock()
}

func schedulerLocation(name string) *time.Location {
	schedulerLocationMu.Lock()
	defer schedulerLocationMu.Unlock()
	if schedulerLocations == nil {
		schedulerLocations = make(map[string]*time.Location)
	}
	if strings.TrimSpace(name) == "" {
		name = "America/New_York"
	}
	if cached := schedulerLocations[name]; cached != nil {
		return cached
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		log.Printf("Warning: invalid server.scheduler.timezone %q; using default %q", name, "America/New_York")
		location, err = time.LoadLocation("America/New_York")
		if err != nil {
			log.Printf("Warning: default server.scheduler.timezone %q unavailable; using UTC", "America/New_York")
			location = time.UTC
		}
	}
	schedulerLocations[name] = location
	return location
}

var (
	schedulerLocationMu sync.Mutex
	schedulerLocations  map[string]*time.Location
)

func scheduledInterval(schedule string) time.Duration {
	switch strings.TrimSpace(schedule) {
	case "@hourly":
		return time.Hour
	case "@daily", "@midnight", "0 0 * * *", "0 2 * * *":
		return 24 * time.Hour
	case "@weekly":
		return 7 * 24 * time.Hour
	case "@monthly":
		return 30 * 24 * time.Hour
	}
	if strings.HasPrefix(schedule, "@every ") {
		if duration, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(schedule, "@every "))); err == nil && duration > 0 {
			return duration
		}
	}
	return 24 * time.Hour
}

func nextScheduledRun(after time.Time, schedule string, location *time.Location) time.Time {
	next, err := scheduler.NextRun(schedule, after, location)
	if err != nil {
		return after.Add(scheduledInterval(schedule))
	}
	return next
}

func cronFieldMatches(field string, value, min, max int) (bool, bool) {
	matched := false
	for _, part := range strings.Split(field, ",") {
		step := 1
		base := part
		if strings.Contains(part, "/") {
			pieces := strings.SplitN(part, "/", 2)
			base = pieces[0]
			parsed, err := strconv.Atoi(pieces[1])
			if err != nil || parsed < 1 {
				return false, false
			}
			step = parsed
		}
		start, end := min, max
		if base != "*" {
			if strings.Contains(base, "-") {
				pieces := strings.SplitN(base, "-", 2)
				first, errFirst := strconv.Atoi(pieces[0])
				last, errLast := strconv.Atoi(pieces[1])
				if errFirst != nil || errLast != nil || first < min || last > max || first > last {
					return false, false
				}
				start, end = first, last
			} else {
				number, err := strconv.Atoi(base)
				if err != nil || number < min || number > max {
					return false, false
				}
				start, end = number, number
			}
		}
		if value >= start && value <= end && (value-start)%step == 0 {
			matched = true
		}
	}
	return matched, true
}

func ResolveBackupDir(dataDir string) string { return resolveBackupDir(dataDir) }

func HandleBackupMaintenance(command string, arguments []string, configDir, dataDir, backupDir string, includeSSL, includeData bool, languages ...string) error {
	return handleBackupMaintenance(command, arguments, configDir, dataDir, backupDir, includeSSL, includeData, languages...)
}

type backupOperationError struct {
	message string
	cause   error
}

func (err backupOperationError) Error() string { return err.message }

func (err backupOperationError) Unwrap() error { return err.cause }

func localizedBackupOperationError(language string, cause error) error {
	return backupOperationError{
		message: i18n.T(language, "cli.backup_operation_failed", map[string]any{"error": cause.Error()}),
		cause:   cause,
	}
}

func RegisterBackupTasks(taskScheduler *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, configDir, dataDir, backupDir, dbPath string, manager *notifications.Manager) {
	registerBackupTasks(taskScheduler, db, cfg, configDir, dataDir, backupDir, dbPath, manager)
}

func BackupAudit(db *database.DB) func(backup.AuditEvent) { return backupAudit(db, "") }

func RetentionPolicy(cfg *config.ServerConfig, directory, password string, audit func(backup.AuditEvent), now time.Time) backup.RetentionPolicy {
	return retentionPolicy(cfg, directory, password, audit, now)
}
