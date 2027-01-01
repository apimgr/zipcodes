package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server"
	"golang.org/x/term"
)

// HandleSecretMaintenance rotates the two manually managed project secrets.
func HandleSecretMaintenance(arguments []string, configDir, dataDir string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(arguments) == 0 || arguments[0] == "help" || arguments[0] == "--help" {
		fmt.Println(i18n.T(language, "cli.secret_help", nil))
		return nil
	}
	if len(arguments) != 2 || arguments[0] != "rotate" || (arguments[1] != "installation_secret" && arguments[1] != "encryption_key") {
		return errors.New(i18n.T(language, "cli.secret_usage", nil))
	}
	name := arguments[1]
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("zipcodes")
	}
	configDir, dataDir, err := resolveMaintenanceAppDirectories(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("resolve application paths: %w", err)
	}
	configPath, err := resolveRuntimeAppPath(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return fmt.Errorf("resolve configuration file: %w", err)
	}
	secretsPath, err := resolveRuntimeAppPath(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		return fmt.Errorf("resolve secrets file: %w", err)
	}
	securityDir, err := resolveProjectPGPSecurityDir(configDir)
	if err != nil {
		return fmt.Errorf("resolve PGP security directory: %w", err)
	}
	cfg, err := config.LoadFileAtResolvedPaths(configPath, secretsPath)
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	reason, err := authorizeSecretRotation(cfg, name, language)
	if err != nil {
		return err
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return fmt.Errorf("open application database: %w", err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := db.InitializeProjectSecrets(); err != nil {
		return fmt.Errorf("initialize project secrets: %w", err)
	}
	releasePGP, err := projectsecurity.LockProjectPGP(securityDir)
	if err != nil {
		return err
	}
	_, recoveryErr := recoverSecretRotation(ctx, cfg, db, securityDir, secretsPath, time.Now().UTC())
	releasePGP()
	if recoveryErr != nil {
		return fmt.Errorf("recover pending secret rotation: %w", recoveryErr)
	}
	projectSecrets, err := db.InitializeProjectSecrets()
	if err != nil {
		return fmt.Errorf("reload project secrets after recovery: %w", err)
	}
	if err := RecoverProjectPGPRotation(ctx, cfg, securityDir, db, projectSecrets["installation_secret"]); err != nil {
		return fmt.Errorf("recover project PGP state: %w", err)
	}
	if err := rejectActivePreviousSecret(db, name); err != nil {
		return err
	}
	if name == "installation_secret" {
		return rotateInstallationSecret(ctx, cfg, db, securityDir, reason)
	}
	return rotateEncryptionKey(ctx, cfg, db, secretsPath, reason)
}

func authorizeSecretRotation(cfg *config.ServerConfig, name string, language ...string) (string, error) {
	resolvedLanguage := "en"
	if len(language) > 0 {
		resolvedLanguage = language[0]
	}
	if cfg == nil {
		return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_config_required", nil))
	}
	root := isElevatedAtStart()
	if !root {
		if cfg.Secrets.Unavailable || cfg.Secrets.InvalidToken || !config.ValidOperatorToken(cfg.Secrets.Server.Token) {
			return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_operator_confirmation_required", nil))
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_operator_confirmation_required", nil))
		}
		fmt.Fprint(os.Stderr, i18n.T(resolvedLanguage, "cli.security_operator_token_prompt", nil))
		provided, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("read operator token: %w", err)
		}
		if subtle.ConstantTimeCompare(provided, []byte(cfg.Secrets.Server.Token)) != 1 {
			return "", errors.New(i18n.T(resolvedLanguage, "cli.operator_token_invalid", nil))
		}
	}
	phrase := "ROTATE " + name
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_typed_confirmation_required", nil))
	}
	fmt.Fprint(os.Stderr, i18n.T(resolvedLanguage, "cli.secret_rotation_confirmation_prompt", map[string]any{"phrase": phrase}))
	provided, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read rotation confirmation: %w", err)
	}
	if subtle.ConstantTimeCompare(provided, []byte(phrase)) != 1 {
		return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_rotation_confirmation_mismatch", nil))
	}
	fmt.Fprint(os.Stderr, i18n.T(resolvedLanguage, "cli.secret_rotation_reason_prompt", nil))
	reason, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("read secret rotation reason: %w", err)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 1024 {
		return "", errors.New(i18n.T(resolvedLanguage, "cli.secret_rotation_reason_invalid", nil))
	}
	return reason, nil
}

func rejectActivePreviousSecret(db *database.DB, name string) error {
	_, found, err := db.GetAppSecret(name + "_previous_until")
	if err != nil {
		return fmt.Errorf("check previous secret rotation: %w", err)
	}
	if !found {
		return nil
	}
	if found {
		return fmt.Errorf("cannot rotate %s while previous-value recovery rows exist; startup cleanup must retire them first", name)
	}
	return nil
}

func rotateInstallationSecret(ctx context.Context, cfg *config.ServerConfig, db *database.DB, securityDir, reason string) error {
	releasePGP, err := projectsecurity.LockProjectPGP(securityDir)
	if err != nil {
		return err
	}
	defer releasePGP()
	oldValue, found, err := db.GetAppSecret("installation_secret")
	if err != nil {
		return fmt.Errorf("load current installation secret: %w", err)
	}
	if !found {
		return errors.New("current installation secret is missing")
	}
	oldSecret, err := base64.StdEncoding.DecodeString(oldValue)
	if err != nil || len(oldSecret) != 32 {
		return errors.New("current installation secret is invalid")
	}
	newSecret := make([]byte, 32)
	if _, err := rand.Read(newSecret); err != nil {
		return fmt.Errorf("generate installation secret: %w", err)
	}
	until := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
	newValue := base64.StdEncoding.EncodeToString(newSecret)
	if err := db.StoreInstallationSecretRotationRecovery(ctx, oldValue, newValue, until, reason); err != nil {
		return fmt.Errorf("store previous installation secret: %w", err)
	}
	if err := db.SetAppSecret("installation_secret", newValue); err != nil {
		return fmt.Errorf("persist new installation secret: %w", err)
	}
	if err := rebaseProjectPrivateKey(securityDir, oldSecret, newSecret); err != nil {
		return fmt.Errorf("re-encrypt project PGP private key: %w", err)
	}
	if err := db.CompleteAppSecretRotationWithAudit(ctx, "installation_secret_rotation_pending", secretRotationAuditEvent("installation_secret", 7, reason)); err != nil {
		return fmt.Errorf("write installation-secret rotation audit event: %w", err)
	}
	return nil
}

func rebaseProjectPrivateKey(securityDir string, oldSecret, newSecret []byte) error {
	filename := filepath.Join(securityDir, "pgp.priv.asc.enc")
	encrypted, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	privateKey, err := projectsecurity.UnlockProjectPrivateKey(oldSecret, encrypted)
	if err != nil {
		return err
	}
	reencrypted, err := projectsecurity.ProtectProjectPrivateKey(newSecret, privateKey)
	if err != nil {
		return err
	}
	return atomicPrivateWrite(filename, reencrypted)
}

func secretRotationAuditEvent(name string, graceDays int, reason ...string) logging.AuditEvent {
	rotationReason := "recovered interrupted rotation"
	if len(reason) > 0 && strings.TrimSpace(reason[0]) != "" {
		rotationReason = strings.TrimSpace(reason[0])
	}
	return logging.AuditEvent{
		Event: "security." + name + "_rotated", Category: "security", ActorType: "operator", Source: "cli",
		TargetType: "secret", TargetID: name,
		Details: map[string]any{"grace_days": graceDays, "reason": rotationReason}, Success: true,
	}
}

func rotateEncryptionKey(ctx context.Context, cfg *config.ServerConfig, db *database.DB, secretsPath, reason string) error {
	oldKey, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil || len(oldKey) != 32 {
		return errors.New("current at-rest encryption key is invalid")
	}
	newKey := make([]byte, 32)
	if _, err := rand.Read(newKey); err != nil {
		return fmt.Errorf("generate at-rest encryption key: %w", err)
	}
	rotatedDNSCredentials, err := config.StageAtRestEncryptionKey(secretsPath, newKey)
	if err != nil {
		return fmt.Errorf("stage new at-rest encryption key: %w", err)
	}
	warm, err := projectsecurity.EncryptAESGCM(newKey, oldKey)
	if err != nil {
		return fmt.Errorf("wrap previous at-rest encryption key: %w", err)
	}
	pending, err := projectsecurity.EncryptAESGCM(oldKey, newKey)
	if err != nil {
		return fmt.Errorf("prepare at-rest encryption-key recovery: %w", err)
	}
	until := time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := db.StoreEncryptionKeyRotationRecovery(ctx, base64.RawStdEncoding.EncodeToString(warm), base64.RawStdEncoding.EncodeToString(pending), until, reason); err != nil {
		return fmt.Errorf("store previous at-rest encryption key: %w", err)
	}
	if err := config.ActivateStagedAtRestEncryptionKey(secretsPath); err != nil {
		return fmt.Errorf("activate staged at-rest encryption key: %w", err)
	}
	cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials = rotatedDNSCredentials
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = rotatedDNSCredentials
	cfg.Secrets.Server.Security.EncryptionKey = hex.EncodeToString(newKey)
	if _, err := db.ReencryptAtRest(ctx, newKey, oldKey); err != nil {
		return fmt.Errorf("re-encrypt at-rest data: %w", err)
	}
	if err := db.CompleteAppSecretRotationWithAudit(ctx, "encryption_key_rotation_pending", secretRotationAuditEvent("encryption_key", 30, reason)); err != nil {
		return fmt.Errorf("write encryption-key rotation audit event: %w", err)
	}
	return nil
}

func atomicPrivateWrite(filename string, contents []byte) error {
	original, err := os.Lstat(filename)
	if err != nil {
		return fmt.Errorf("inspect private key path: %w", err)
	}
	if original.Mode()&os.ModeSymlink != 0 || !original.Mode().IsRegular() {
		return fmt.Errorf("refuse to replace non-regular private key path %s", filename)
	}
	directory := filepath.Dir(filename)
	temporary, err := os.CreateTemp(directory, ".secret-rotation-*.tmp")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer func() { _ = os.Remove(name) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(contents); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	current, err := os.Lstat(filename)
	if err != nil {
		return fmt.Errorf("recheck private key path before replacement: %w", err)
	}
	if !current.Mode().IsRegular() || !os.SameFile(original, current) {
		return fmt.Errorf("private key path changed before replacement: %s", filename)
	}
	if err := os.Rename(name, filename); err != nil {
		return err
	}
	directoryHandle, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer func() { _ = directoryHandle.Close() }()
	return directoryHandle.Sync()
}

func previousEncryptionKey(db *database.DB, current []byte) ([]byte, bool, error) {
	value, found, err := db.GetAppSecret("encryption_key_previous")
	if err != nil {
		return nil, false, err
	}
	until, hasUntil, err := db.GetAppSecret("encryption_key_previous_until")
	if err != nil {
		return nil, false, err
	}
	if found != hasUntil {
		return nil, false, errors.New("incomplete previous at-rest encryption-key rotation state")
	}
	if !found {
		return nil, false, nil
	}
	if _, err := time.Parse(time.RFC3339Nano, until); err != nil {
		return nil, false, errors.New("previous at-rest encryption-key expiry is invalid")
	}
	warm, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil {
		return nil, false, fmt.Errorf("decode previous encryption key")
	}
	previous, err := projectsecurity.DecryptAESGCM(current, warm)
	if err != nil || len(previous) != 32 {
		return nil, false, fmt.Errorf("decrypt previous encryption key")
	}
	return previous, true, nil
}

func ensureEncryptionKeyRecoveryState(ctx context.Context, db *database.DB, oldKey, newKey []byte, now time.Time) error {
	previousValue, previousFound, err := db.GetAppSecret("encryption_key_previous")
	if err != nil {
		return err
	}
	untilValue, untilFound, err := db.GetAppSecret("encryption_key_previous_until")
	if err != nil {
		return err
	}
	if previousFound {
		wrapped, decodeErr := base64.RawStdEncoding.DecodeString(previousValue)
		previous, decryptErr := projectsecurity.DecryptAESGCM(newKey, wrapped)
		if decodeErr == nil && decryptErr == nil && len(previous) == 32 {
			if subtle.ConstantTimeCompare(previous, oldKey) != 1 {
				return errors.New("staged encryption key does not match persisted previous-key state")
			}
			if untilFound {
				if _, parseErr := time.Parse(time.RFC3339Nano, untilValue); parseErr == nil {
					return nil
				}
			}
		}
	}

	until := now.UTC().Add(30 * 24 * time.Hour)
	if untilFound {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, untilValue); parseErr == nil {
			until = parsed
		}
	}
	warm, err := projectsecurity.EncryptAESGCM(newKey, oldKey)
	if err != nil {
		return fmt.Errorf("wrap previous at-rest encryption key: %w", err)
	}
	pending, err := projectsecurity.EncryptAESGCM(oldKey, newKey)
	if err != nil {
		return fmt.Errorf("prepare at-rest encryption-key recovery: %w", err)
	}
	if err := db.StoreEncryptionKeyRotationRecovery(ctx, base64.RawStdEncoding.EncodeToString(warm), base64.RawStdEncoding.EncodeToString(pending), until.Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("persist at-rest encryption-key recovery state: %w", err)
	}
	return nil
}

func initializeAndRecoverRuntimeSecrets(ctx context.Context, cfg *config.ServerConfig, db *database.DB, securityDir, secretsPath string, now time.Time) (map[string][]byte, []byte, error) {
	if db == nil {
		return nil, nil, errors.New("database is required for project secret initialization")
	}
	if _, err := db.InitializeProjectSecrets(); err != nil {
		return nil, nil, fmt.Errorf("initialize project secrets before recovery: %w", err)
	}
	previousInstallationSecret, err := recoverSecretRotation(ctx, cfg, db, securityDir, secretsPath, now)
	if err != nil {
		return nil, nil, fmt.Errorf("recover project secret rotation: %w", err)
	}
	projectSecrets, err := db.InitializeProjectSecrets()
	if err != nil {
		return nil, nil, fmt.Errorf("reload project secrets after recovery: %w", err)
	}
	return projectSecrets, previousInstallationSecret, nil
}

func previousInstallationSecret(db *database.DB) ([]byte, bool, error) {
	value, found, err := db.GetAppSecret("installation_secret_previous")
	if err != nil {
		return nil, false, err
	}
	until, hasUntil, err := db.GetAppSecret("installation_secret_previous_until")
	if err != nil {
		return nil, false, err
	}
	if found != hasUntil {
		return nil, false, errors.New("incomplete previous installation-secret rotation state")
	}
	if !found {
		return nil, false, nil
	}
	if _, err := time.Parse(time.RFC3339Nano, until); err != nil {
		return nil, false, errors.New("previous installation-secret expiry is invalid")
	}
	previous, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(previous) != 32 {
		return nil, false, errors.New("previous installation secret is invalid")
	}
	return previous, true, nil
}

func recoverSecretRotation(ctx context.Context, cfg *config.ServerConfig, db *database.DB, securityDir, secretsPath string, now time.Time) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	installationRotationPending := false
	if err := recoverAtRestEncryptionKeyRotation(ctx, cfg, db, secretsPath, now); err != nil {
		return nil, err
	}
	if pending, found, pendingErr := db.GetAppSecret("installation_secret_rotation_pending"); pendingErr != nil {
		return nil, pendingErr
	} else if found {
		secret, decodeErr := base64.StdEncoding.DecodeString(pending)
		if decodeErr != nil || len(secret) != 32 {
			return nil, errors.New("pending installation-secret recovery value is invalid")
		}
		if err := db.SetAppSecret("installation_secret", pending); err != nil {
			return nil, fmt.Errorf("finish installation-secret rotation: %w", err)
		}
		installationRotationPending = true
	}
	currentInstallation, found, err := db.GetAppSecret("installation_secret")
	if err != nil {
		return nil, fmt.Errorf("load current installation secret: %w", err)
	}
	if !found {
		return nil, errors.New("current installation secret is missing")
	}
	currentSecret, err := base64.StdEncoding.DecodeString(currentInstallation)
	if err != nil || len(currentSecret) != 32 {
		return nil, errors.New("current installation secret is invalid")
	}
	previousSecret, hasPreviousSecret, err := previousInstallationSecret(db)
	if err != nil {
		return nil, err
	}
	if hasPreviousSecret {
		if err := recoverProjectPrivateKey(securityDir, currentSecret, previousSecret); err != nil {
			return nil, err
		}
		if installationRotationPending {
			reason, reasonErr := secretRotationReason(db, "installation_secret")
			if reasonErr != nil {
				return nil, reasonErr
			}
			if err := db.CompleteAppSecretRotationWithAudit(ctx, "installation_secret_rotation_pending", secretRotationAuditEvent("installation_secret", 7, reason)); err != nil {
				return nil, fmt.Errorf("complete recovered installation-secret rotation: %w", err)
			}
		}
		if _, err := db.RemoveExpiredPreviousSecret(ctx, "installation_secret", now); err != nil {
			return nil, fmt.Errorf("retire previous installation secret: %w", err)
		}
	}
	until, hasUntil, err := db.GetAppSecret("installation_secret_previous_until")
	if err != nil {
		return nil, err
	}
	if !hasPreviousSecret || !hasUntil {
		return nil, nil
	}
	expires, err := time.Parse(time.RFC3339Nano, until)
	if err != nil {
		return nil, errors.New("previous installation-secret expiry is invalid")
	}
	if !now.Before(expires) {
		return nil, nil
	}
	return previousSecret, nil
}

func recoverAtRestEncryptionKeyRotation(ctx context.Context, cfg *config.ServerConfig, db *database.DB, secretsPath string, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	currentKey, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil || len(currentKey) != 32 {
		return errors.New("current at-rest encryption key is invalid")
	}
	stagedKey, stagedDNSCredentials, hasStagedKey, err := config.LoadStagedAtRestEncryptionKey(secretsPath)
	if err != nil {
		return err
	}
	if hasStagedKey {
		if subtle.ConstantTimeCompare(stagedKey, currentKey) == 1 {
			if err := config.RemoveStagedAtRestEncryptionKey(secretsPath); err != nil {
				return err
			}
		} else {
			pendingText, pendingFound, pendingErr := db.GetAppSecret("encryption_key_rotation_pending")
			if pendingErr != nil {
				return pendingErr
			}
			if pendingFound {
				pending, decodeErr := base64.RawStdEncoding.DecodeString(pendingText)
				if decodeErr != nil {
					return errors.New("pending encryption-key recovery value is invalid")
				}
				pendingKey, decryptErr := projectsecurity.DecryptAESGCM(currentKey, pending)
				if decryptErr != nil || subtle.ConstantTimeCompare(pendingKey, stagedKey) != 1 {
					return errors.New("staged and persisted encryption-key recovery values disagree")
				}
			}
			if err := ensureEncryptionKeyRecoveryState(ctx, db, currentKey, stagedKey, now); err != nil {
				return err
			}
			if err := config.ActivateStagedAtRestEncryptionKey(secretsPath); err != nil {
				return err
			}
			currentKey = stagedKey
			cfg.Secrets.Server.Security.EncryptionKey = hex.EncodeToString(stagedKey)
			cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials = stagedDNSCredentials
			cfg.Server.SSL.LetsEncrypt.DNSCredentials = stagedDNSCredentials
		}
	}
	pendingText, pendingFound, pendingErr := db.GetAppSecret("encryption_key_rotation_pending")
	if pendingErr != nil {
		return pendingErr
	}
	if pendingFound {
		pending, decodeErr := base64.RawStdEncoding.DecodeString(pendingText)
		if decodeErr != nil {
			return errors.New("pending encryption-key recovery value is invalid")
		}
		if newKey, decryptErr := projectsecurity.DecryptAESGCM(currentKey, pending); decryptErr == nil && len(newKey) == 32 {
			if rotateErr := ensureEncryptionKeyRecoveryState(ctx, db, currentKey, newKey, now); rotateErr != nil {
				return fmt.Errorf("restore at-rest encryption-key recovery state: %w", rotateErr)
			}
			rotatedDNSCredentials, rotateErr := config.StageAtRestEncryptionKey(secretsPath, newKey)
			if rotateErr != nil {
				return fmt.Errorf("stage recovered encryption-key rotation: %w", rotateErr)
			}
			if rotateErr = config.ActivateStagedAtRestEncryptionKey(secretsPath); rotateErr != nil {
				return fmt.Errorf("activate recovered encryption-key rotation: %w", rotateErr)
			}
			currentKey = newKey
			cfg.Secrets.Server.Security.EncryptionKey = hex.EncodeToString(newKey)
			cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials = rotatedDNSCredentials
			cfg.Server.SSL.LetsEncrypt.DNSCredentials = rotatedDNSCredentials
		} else if _, hasPrevious, previousErr := previousEncryptionKey(db, currentKey); previousErr != nil || !hasPrevious {
			return errors.New("encryption-key rotation recovery state cannot be opened")
		}
	}
	if !hasStagedKey && !pendingFound {
		wrappedPrevious, found, previousErr := db.GetAppSecret("encryption_key_previous")
		if previousErr != nil {
			return previousErr
		}
		if found {
			wrapped, decodeErr := base64.RawStdEncoding.DecodeString(wrappedPrevious)
			previous, decryptErr := projectsecurity.DecryptAESGCM(currentKey, wrapped)
			if decodeErr != nil || decryptErr != nil || len(previous) != 32 {
				for _, name := range []string{"encryption_key_previous", "encryption_key_previous_until"} {
					if err := db.DeleteAppSecret(name); err != nil {
						return fmt.Errorf("discard incomplete encryption-key recovery state: %w", err)
					}
				}
			}
		}
	}
	previousKey, hasPreviousKey, err := previousEncryptionKey(db, currentKey)
	if err != nil {
		return err
	}
	if hasPreviousKey {
		if _, err := db.ReencryptAtRest(ctx, currentKey, previousKey); err != nil {
			return fmt.Errorf("resume at-rest data encryption: %w", err)
		}
		if _, err := db.RemoveExpiredPreviousSecret(ctx, "encryption_key", now); err != nil {
			return fmt.Errorf("retire previous encryption key: %w", err)
		}
	}
	if _, found, err := db.GetAppSecret("encryption_key_rotation_pending"); err != nil {
		return err
	} else if found {
		reason, reasonErr := secretRotationReason(db, "encryption_key")
		if reasonErr != nil {
			return reasonErr
		}
		if err := db.CompleteAppSecretRotationWithAudit(ctx, "encryption_key_rotation_pending", secretRotationAuditEvent("encryption_key", 30, reason)); err != nil {
			return fmt.Errorf("complete recovered at-rest encryption-key rotation: %w", err)
		}
	}
	return nil
}

func rotateDueHMACSecrets(ctx context.Context, db *database.DB, now time.Time, forceCSRF bool) error {
	for _, item := range []struct {
		name  string
		age   time.Duration
		force bool
	}{
		{name: "csrf_token_secret", age: 180 * 24 * time.Hour, force: forceCSRF},
	} {
		_, hasPrevious, err := db.GetAppSecret(item.name + "_previous")
		if err != nil {
			return fmt.Errorf("check previous %s secret: %w", item.name, err)
		}
		until, hasUntil, err := db.GetAppSecret(item.name + "_previous_until")
		if err != nil {
			return err
		}
		if hasPrevious != hasUntil {
			return fmt.Errorf("incomplete %s previous-secret rotation state", item.name)
		}
		if hasUntil {
			expires, err := time.Parse(time.RFC3339Nano, until)
			if err != nil {
				return fmt.Errorf("invalid %s previous-secret expiry", item.name)
			}
			if now.Before(expires) {
				continue
			}
			if _, err := db.RemoveExpiredPreviousSecret(ctx, item.name, now); err != nil {
				return fmt.Errorf("retire expired %s secret: %w", item.name, err)
			}
		}
		updated, found, err := db.GetAppSecretUpdatedAt(item.name)
		if err != nil {
			return err
		}
		if !found || !item.force && now.Sub(updated) < item.age {
			continue
		}
		previous, found, err := db.GetAppSecret(item.name)
		if err != nil {
			return fmt.Errorf("load %s secret for automatic rotation: %w", item.name, err)
		}
		if !found {
			return fmt.Errorf("%s secret is missing", item.name)
		}
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return fmt.Errorf("generate %s: %w", item.name, err)
		}
		graceUntil := now.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
		action := "security." + item.name + "_rotated"
		event := logging.AuditEvent{Event: action, Category: "security", ActorType: "system", Source: "scheduler", TargetType: "secret", TargetID: item.name, Details: map[string]any{"grace_days": 7, "automatic": true}, Success: true}
		if err := db.RotateAppSecretWithAudit(ctx, item.name, previous, base64.StdEncoding.EncodeToString(secret), graceUntil, event); err != nil {
			return fmt.Errorf("rotate %s atomically: %w", item.name, err)
		}
	}
	return nil
}

func rotateDueCookieSigningKey(ctx context.Context, db *database.DB, now time.Time) error {
	if db == nil {
		return errors.New("database is required for cookie signing key rotation")
	}
	return rotateDueCookieSigningKeyWithDegradedState(ctx, db, now, db.IsDegraded())
}

func rotateDueCookieSigningKeyWithDegradedState(ctx context.Context, db *database.DB, now time.Time, degraded bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if degraded {
		return nil
	}
	_, previousExists, err := db.GetAppSecret("cookie_signing_key_previous")
	if err != nil {
		return fmt.Errorf("check previous cookie signing key: %w", err)
	}
	previousUntil, expiryExists, err := db.GetAppSecret("cookie_signing_key_previous_until")
	if err != nil {
		return fmt.Errorf("check previous cookie signing key expiry: %w", err)
	}
	if previousExists != expiryExists {
		return errors.New("incomplete cookie signing-key previous-secret rotation state")
	}
	if expiryExists {
		if _, err := time.Parse(time.RFC3339Nano, previousUntil); err != nil {
			return errors.New("invalid cookie signing-key previous-secret expiry")
		}
		return nil
	}
	updated, found, err := db.GetAppSecretUpdatedAt("cookie_signing_key")
	if err != nil {
		return fmt.Errorf("read cookie signing key age: %w", err)
	}
	if !found {
		return errors.New("cookie signing key is missing")
	}
	if !cookieSigningKeyRotationDue(now, updated, found, previousExists, degraded) {
		return nil
	}
	previous, found, err := db.GetAppSecret("cookie_signing_key")
	if err != nil {
		return fmt.Errorf("load cookie signing key for automatic rotation: %w", err)
	}
	if !found {
		return errors.New("cookie signing key is missing")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("generate cookie signing key: %w", err)
	}
	event := logging.AuditEvent{Event: "security.cookie_signing_key_rotated", Category: "security", ActorType: "system", Source: "scheduler", TargetType: "secret", TargetID: "cookie_signing_key", Details: map[string]any{"reason": "scheduled 90-day rotation", "grace_days": 7, "automatic": true, "recovered": false}, Success: true}
	if err := db.RotateAppSecretWithAudit(ctx, "cookie_signing_key", previous, base64.StdEncoding.EncodeToString(secret), now.Add(7*24*time.Hour).Format(time.RFC3339Nano), event); err != nil {
		return fmt.Errorf("rotate cookie signing key atomically: %w", err)
	}
	return nil
}

func cookieSigningKeyRotationDue(now, updated time.Time, keyFound, previousKeyExists, degraded bool) bool {
	return keyFound && !previousKeyExists && !degraded && now.Sub(updated) >= 90*24*time.Hour
}

func cleanupExpiredHMACPreviousSecrets(ctx context.Context, db *database.DB, now time.Time) error {
	for _, name := range []string{"cookie_signing_key", "csrf_token_secret"} {
		_, previousExists, err := db.GetAppSecret(name + "_previous")
		if err != nil {
			return fmt.Errorf("read %s previous secret: %w", name, err)
		}
		until, found, err := db.GetAppSecret(name + "_previous_until")
		if err != nil {
			return fmt.Errorf("read %s previous-secret expiry: %w", name, err)
		}
		if previousExists != found {
			return fmt.Errorf("incomplete %s previous-secret rotation state", name)
		}
		if !previousExists {
			continue
		}
		expires, err := time.Parse(time.RFC3339Nano, until)
		if err != nil {
			return fmt.Errorf("invalid %s previous-secret expiry", name)
		}
		if !now.Before(expires) {
			if _, err := db.RemoveExpiredPreviousSecret(ctx, name, now); err != nil {
				return fmt.Errorf("retire expired %s secret: %w", name, err)
			}
		}
	}
	return nil
}

func refreshCSRFSecretKeys(db *database.DB, now time.Time) error {
	return refreshCSRFSecretKeysContext(context.Background(), db, now)
}

func refreshRuntimeCSRFSecretKeys(db *database.DB, now time.Time) error {
	if err := refreshCSRFSecretKeys(db, now); err != nil {
		server.ConfigureCSRFSecrets(nil, nil, time.Time{})
		return err
	}
	return nil
}

func refreshCSRFSecretKeysContext(ctx context.Context, db *database.DB, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	currentValue, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil {
		return err
	}
	if !found {
		return errors.New("CSRF secret is missing")
	}
	current, err := base64.StdEncoding.DecodeString(currentValue)
	if err != nil || len(current) != 32 {
		return errors.New("CSRF secret is invalid")
	}
	var previous []byte
	var until time.Time
	if previousValue, exists, previousErr := db.GetAppSecret("csrf_token_secret_previous"); previousErr != nil {
		return previousErr
	} else if exists {
		previous, err = base64.StdEncoding.DecodeString(previousValue)
		if err != nil || len(previous) != 32 {
			return errors.New("previous CSRF secret is invalid")
		}
		untilValue, hasUntil, untilErr := db.GetAppSecret("csrf_token_secret_previous_until")
		if untilErr != nil {
			return untilErr
		}
		if !hasUntil {
			return errors.New("previous CSRF secret expiry is missing")
		}
		until, err = time.Parse(time.RFC3339Nano, untilValue)
		if err != nil {
			return errors.New("previous CSRF secret expiry is invalid")
		}
		if !now.Before(until) {
			previous = nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	server.ConfigureCSRFSecrets(current, previous, until)
	return nil
}

func recoverProjectPrivateKey(securityDir string, currentSecret, previousSecret []byte) error {
	filename := filepath.Join(securityDir, "pgp.priv.asc.enc")
	encrypted, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := projectsecurity.UnlockProjectPrivateKey(currentSecret, encrypted); err == nil {
		return nil
	}
	privateKey, err := projectsecurity.UnlockProjectPrivateKey(previousSecret, encrypted)
	if err != nil {
		return fmt.Errorf("decrypt PGP private key with current or previous installation secret")
	}
	reencrypted, err := projectsecurity.ProtectProjectPrivateKey(currentSecret, privateKey)
	if err != nil {
		return fmt.Errorf("re-encrypt PGP private key with current installation secret: %w", err)
	}
	return atomicPrivateWrite(filename, reencrypted)
}

func secretRotationReason(db *database.DB, name string) (string, error) {
	reason, found, err := db.GetAppSecret(name + "_rotation_reason")
	if err != nil {
		return "", fmt.Errorf("load %s rotation reason: %w", name, err)
	}
	if !found || strings.TrimSpace(reason) == "" {
		return "recovered interrupted rotation", nil
	}
	return strings.TrimSpace(reason), nil
}
