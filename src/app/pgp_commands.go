package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"golang.org/x/term"
)

type projectPGPMetadata struct {
	Fingerprint         string            `json:"fingerprint"`
	CreatedAt           time.Time         `json:"created_at"`
	ExpiresAt           time.Time         `json:"expires_at"`
	LastRotatedAt       *time.Time        `json:"last_rotated_at,omitempty"`
	KeyserversPublished map[string]string `json:"keyservers_published,omitempty"`
	Revoked             bool              `json:"revoked"`
}

type localizedPGPError struct {
	message string
	cause   error
}

func (err localizedPGPError) Error() string { return err.message }
func (err localizedPGPError) Unwrap() error { return err.cause }

func pgpTranslationError(message string) error {
	return localizedPGPError{message: message}
}

func pgpOperationError(language string, cause error) error {
	if cause == nil {
		return nil
	}
	var localized localizedPGPError
	if errors.As(cause, &localized) {
		return cause
	}
	return localizedPGPError{message: i18n.T(language, "cli.pgp_operation_failed", nil), cause: cause}
}

func handlePGPMaintenance(args []string, configDir, dataDir string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Println(i18n.T(language, "cli.pgp_help", nil))
		return nil
	}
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
	cfg, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return pgpOperationError(language, fmt.Errorf("load server configuration: %w", err))
	}
	if err := authorizeSecurityMaintenance(cfg, language); err != nil {
		return err
	}
	dbPath := cfg.Server.Database.URL
	if dbPath == "" {
		dbPath = filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
	}
	if cfg.Server.Database.Driver != "" && cfg.Server.Database.Driver != "sqlite" {
		return pgpTranslationError(i18n.T(language, "cli.security_unsupported_driver", map[string]any{"driver": cfg.Server.Database.Driver}))
	}
	db, err := database.Initialize(dbPath)
	if err != nil {
		return pgpOperationError(language, fmt.Errorf("open application database: %w", err))
	}
	defer func() { _ = db.Close() }()
	secrets, err := db.InitializeProjectSecrets()
	if err != nil {
		return pgpOperationError(language, fmt.Errorf("load project secrets: %w", err))
	}
	securityDir := filepath.Join(configDir, "security")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		return pgpOperationError(language, fmt.Errorf("create private security directory: %w", err))
	}
	if err := os.Chmod(securityDir, 0o700); err != nil {
		return pgpOperationError(language, fmt.Errorf("secure private security directory: %w", err))
	}
	release, err := projectsecurity.LockProjectPGP(securityDir)
	if err != nil {
		return pgpOperationError(language, err)
	}
	defer release()
	if err := recoverProjectPGPRotation(context.Background(), cfg, securityDir, db, secrets["installation_secret"]); err != nil {
		return pgpOperationError(language, fmt.Errorf("recover project PGP state: %w", err))
	}
	return pgpOperationError(language, runPGPAction(args, securityDir, db, secrets["installation_secret"], cfg, language))
}

func HandlePGPMaintenance(args []string, configDir, dataDir string, languages ...string) error {
	return handlePGPMaintenance(args, configDir, dataDir, languages...)
}

func RecoverProjectPGPRotation(ctx context.Context, cfg *config.ServerConfig, securityDir string, db *database.DB, installationSecret []byte) error {
	return recoverProjectPGPRotation(ctx, cfg, securityDir, db, installationSecret)
}

func runPGPAction(args []string, securityDir string, db *database.DB, installationSecret []byte, cfg *config.ServerConfig, languages ...string) (result error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	defer func() {
		result = pgpOperationError(language, result)
	}()
	if len(args) == 0 {
		return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
	}
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	switch args[0] {
	case "generate":
		if len(args) != 1 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		if _, err := os.Stat(privatePath); err == nil {
			return pgpTranslationError(i18n.T(language, "cli.pgp_keypair_exists", nil))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect existing project key: %w", err)
		}
		if _, err := os.Stat(publicPath); err == nil {
			return pgpTranslationError(i18n.T(language, "cli.pgp_public_key_exists", nil))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect existing project public key: %w", err)
		}
		identity := projectPGPIdentity(cfg)
		entity, privateKey, publicKey, err := projectsecurity.GenerateProjectKey(identity, time.Now().UTC())
		if err != nil {
			return err
		}
		encrypted, err := projectsecurity.ProtectProjectPrivateKey(installationSecret, privateKey)
		if err != nil {
			return err
		}
		metadata := projectPGPMetadata{Fingerprint: projectsecurity.ProjectKeyFingerprint(entity), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(2 * 365 * 24 * time.Hour), KeyserversPublished: map[string]string{}}
		if err := writePGPFiles(publicPath, publicKey, privatePath, encrypted); err != nil {
			return err
		}
		if err := savePGPMetadata(db, metadata); err != nil {
			_ = os.Remove(publicPath)
			_ = os.Remove(privatePath)
			return err
		}
		if err := db.RecordAuditEventFromSource("security", "security.pgp_generated", "cli", "", "pgp_key", metadata.Fingerprint, map[string]any{"fingerprint": metadata.Fingerprint}, true); err != nil {
			return fmt.Errorf("audit project key generation: %w", err)
		}
		if err := publishProjectKeyservers(context.Background(), cfg, securityDir, db); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(language, "cli.pgp_publish_pending_warning", nil))
		}
		fmt.Println(i18n.T(language, "cli.pgp_generated", map[string]any{"fingerprint": metadata.Fingerprint}))
		return nil
	case "rotate":
		if len(args) != 1 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		return rotateProjectPGPKey(context.Background(), cfg, securityDir, db, installationSecret)
	case "export":
		if len(args) < 2 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		switch args[1] {
		case "public":
			if len(args) > 3 {
				return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
			}
			key, err := os.ReadFile(publicPath)
			if err != nil {
				return fmt.Errorf("read project public key: %w", err)
			}
			if len(args) == 3 {
				return writePrivateModeFile(args[2], key)
			}
			_, err = os.Stdout.Write(key)
			return err
		case "private":
			if len(args) != 3 {
				return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
			}
			reason, err := confirmPGPExport(cfg.Secrets.Server.Token, language)
			if err != nil {
				return err
			}
			operator, err := currentPGPOperatorName()
			if err != nil {
				return err
			}
			operatorIdentity, err := projectPGPExportIdentity(cfg)
			if err != nil {
				return err
			}
			rateKey := pgpExportRateLimitKey(operatorIdentity)
			if err := checkPGPExportRateLimit(db, rateKey); err != nil {
				return err
			}
			stored, err := os.ReadFile(privatePath)
			if err != nil {
				return fmt.Errorf("read encrypted project private key: %w", err)
			}
			privateKey, err := projectsecurity.UnlockProjectPrivateKey(installationSecret, stored)
			if err != nil {
				return err
			}
			if err := writePrivateModeFile(args[2], privateKey); err != nil {
				return err
			}
			if err := db.SetAppSecret(rateKey, time.Now().UTC().Format(time.RFC3339)); err != nil {
				return fmt.Errorf("record private key export time: %w", err)
			}
			metadata, _ := loadPGPMetadata(db)
			if err := db.RecordAuditEventFromSource("security", "security.private_key_exported", "cli", operatorSourceIP(), "pgp_key", metadata.Fingerprint, map[string]any{"operator": operator, "operator_ip": operatorSourceIP(), "reason": reason}, true); err != nil {
				return fmt.Errorf("audit private key export: %w", err)
			}
			return nil
		default:
			return pgpTranslationError(i18n.T(language, "cli.pgp_unknown_export", map[string]any{"type": args[1]}))
		}
	case "import":
		if len(args) != 2 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		if _, err := os.Stat(privatePath); err == nil {
			return pgpTranslationError(i18n.T(language, "cli.pgp_keypair_exists", nil))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect existing project key: %w", err)
		}
		fmt.Fprint(os.Stderr, i18n.T(language, "cli.pgp_import_prompt", nil))
		confirmationReader := bufio.NewReader(os.Stdin)
		if err := confirmPGPImport(confirmationReader, language); err != nil {
			return err
		}
		input, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("read imported private key: %w", err)
		}
		entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(input))
		if err != nil || len(entities) != 1 || entities[0].PrivateKey == nil {
			return pgpTranslationError(i18n.T(language, "cli.pgp_import_format_invalid", nil))
		}
		for _, subkey := range entities[0].Subkeys {
			if subkey.PrivateKey == nil {
				return pgpTranslationError(i18n.T(language, "cli.pgp_import_subkey_missing", nil))
			}
		}
		fingerprint := projectsecurity.ProjectKeyFingerprint(entities[0])
		expectedIdentity := projectPGPIdentity(cfg)
		identityMatches := false
		for _, identity := range entities[0].Identities {
			if identity != nil && identity.UserId != nil && identity.UserId.Id == expectedIdentity {
				identityMatches = true
			}
		}
		if !identityMatches {
			fmt.Fprint(os.Stderr, i18n.T(language, "cli.pgp_import_mismatch_prompt", map[string]any{"identity": expectedIdentity}))
			confirmation, err := readPGPConfirmationFrom(confirmationReader)
			if err != nil {
				return err
			}
			if confirmation != "IMPORT MISMATCH" {
				return pgpTranslationError(i18n.T(language, "cli.pgp_import_cancelled", nil))
			}
		}
		if err := entities[0].DecryptPrivateKeys(nil); err != nil {
			return pgpTranslationError(i18n.T(language, "cli.pgp_import_passphrase_locked", nil))
		}
		var private bytes.Buffer
		privateWriter, err := armor.Encode(&private, openpgp.PrivateKeyType, nil)
		if err != nil {
			return fmt.Errorf("armor imported private key: %w", err)
		}
		if err := entities[0].SerializePrivate(privateWriter, nil); err != nil {
			_ = privateWriter.Close()
			return fmt.Errorf("serialize imported private key: %w", err)
		}
		if err := privateWriter.Close(); err != nil {
			return fmt.Errorf("finish imported private key: %w", err)
		}
		protected, err := projectsecurity.ProtectProjectPrivateKey(installationSecret, private.Bytes())
		if err != nil {
			return err
		}
		var public bytes.Buffer
		publicWriter, err := armor.Encode(&public, openpgp.PublicKeyType, nil)
		if err != nil {
			return fmt.Errorf("armor imported public key: %w", err)
		}
		if err := entities[0].Serialize(publicWriter); err != nil {
			_ = publicWriter.Close()
			return fmt.Errorf("serialize imported public key: %w", err)
		}
		if err := publicWriter.Close(); err != nil {
			return fmt.Errorf("finish imported public key: %w", err)
		}
		metadata := projectPGPMetadata{Fingerprint: fingerprint, CreatedAt: entities[0].PrimaryKey.CreationTime, ExpiresAt: entities[0].PrimaryKey.CreationTime.Add(2 * 365 * 24 * time.Hour), KeyserversPublished: map[string]string{}}
		if err := writePGPFiles(publicPath, public.Bytes(), privatePath, protected); err != nil {
			return err
		}
		if err := savePGPMetadata(db, metadata); err != nil {
			_ = os.Remove(publicPath)
			_ = os.Remove(privatePath)
			return err
		}
		return db.RecordAuditEventFromSource("security", "security.pgp_imported", "cli", "", "pgp_key", fingerprint, map[string]any{"fingerprint": fingerprint}, true)
	case "delete":
		if len(args) != 1 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		fmt.Fprint(os.Stderr, i18n.T(language, "cli.pgp_delete_prompt", nil))
		confirmation, err := readPGPConfirmation()
		if err != nil {
			return err
		}
		if confirmation != "DELETE KEY" {
			return pgpTranslationError(i18n.T(language, "cli.pgp_delete_cancelled", nil))
		}
		metadata, found := loadPGPMetadata(db)
		for _, keyPath := range []string{privatePath, publicPath, filepath.Join(securityDir, "pgp.priv.old.asc.enc"), filepath.Join(securityDir, "pgp.pub.asc.sig")} {
			if err := os.Remove(keyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove project PGP key material: %w", err)
			}
		}
		if !found {
			metadata.Fingerprint = ""
		}
		metadata.Revoked = true
		if err := savePGPMetadata(db, metadata); err != nil {
			return err
		}
		if err := config.PersistPGPPublication(false); err != nil {
			return fmt.Errorf("disable public PGP key publication: %w", err)
		}
		return db.RecordAuditEventFromSource("security", "security.pgp_deleted", "cli", "", "pgp_key", metadata.Fingerprint, map[string]any{"fingerprint": metadata.Fingerprint}, true)
	case "publish":
		if len(args) != 1 {
			return pgpTranslationError(i18n.T(language, "cli.pgp_invalid_arguments", nil))
		}
		return publishProjectKeyservers(context.Background(), cfg, securityDir, db)
	default:
		return pgpTranslationError(i18n.T(language, "cli.pgp_unknown_action", map[string]any{"action": args[0]}))
	}
}

func rotateProjectPGPKey(ctx context.Context, cfg *config.ServerConfig, securityDir string, db *database.DB, installationSecret []byte) error {
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	newPublicPath := publicPath + ".new"
	newPrivatePath := privatePath + ".new"
	newSignaturePath := filepath.Join(securityDir, "pgp.pub.asc.sig.new")
	rollbackPublicPath := filepath.Join(securityDir, ".pgp.rollback.pub")
	rollbackPrivatePath := filepath.Join(securityDir, ".pgp.rollback.private")
	rollbackSignaturePath := filepath.Join(securityDir, ".pgp.rollback.signature")
	rollbackSignatureAbsentPath := filepath.Join(securityDir, ".pgp.rollback.signature.absent")
	oldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		return fmt.Errorf("read current project private key: %w", err)
	}
	oldPublic, err := os.ReadFile(publicPath)
	if err != nil {
		return fmt.Errorf("read current project public key: %w", err)
	}
	oldSignaturePath := filepath.Join(securityDir, "pgp.pub.asc.sig")
	oldSignature, signatureErr := os.ReadFile(oldSignaturePath)
	if signatureErr != nil && !errors.Is(signatureErr, os.ErrNotExist) {
		return fmt.Errorf("read current project key signature: %w", signatureErr)
	}
	entity, newPrivate, newPublic, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
	if err != nil {
		return err
	}
	encryptedNewPrivate, err := projectsecurity.ProtectProjectPrivateKey(installationSecret, newPrivate)
	if err != nil {
		return err
	}
	signature, err := projectsecurity.SignProjectPublicKey(installationSecret, oldPrivate, newPublic)
	if err != nil {
		return err
	}
	rollbackFiles := []struct {
		path string
		data []byte
	}{{rollbackPublicPath, oldPublic}, {rollbackPrivatePath, oldPrivate}}
	if signatureErr == nil {
		rollbackFiles = append(rollbackFiles, struct {
			path string
			data []byte
		}{rollbackSignaturePath, oldSignature})
	} else {
		rollbackFiles = append(rollbackFiles, struct {
			path string
			data []byte
		}{rollbackSignatureAbsentPath, []byte("absent\n")})
	}
	for _, rollback := range rollbackFiles {
		if err := writePrivateModeFile(rollback.path, rollback.data); err != nil {
			removePGPStages(newPublicPath, newPrivatePath, newSignaturePath, rollbackPublicPath, rollbackPrivatePath, rollbackSignaturePath, rollbackSignatureAbsentPath)
			return fmt.Errorf("stage rollback copy of project key: %w", err)
		}
	}
	for _, staged := range []struct {
		path string
		data []byte
	}{{newPublicPath, newPublic}, {newPrivatePath, encryptedNewPrivate}, {newSignaturePath, signature}} {
		if err := writePrivateModeFile(staged.path, staged.data); err != nil {
			removePGPStages(newPublicPath, newPrivatePath, newSignaturePath, rollbackPublicPath, rollbackPrivatePath, rollbackSignaturePath, rollbackSignatureAbsentPath)
			return err
		}
	}
	rotatedAt := time.Now().UTC()
	metadata := projectPGPMetadata{Fingerprint: projectsecurity.ProjectKeyFingerprint(entity), CreatedAt: rotatedAt, ExpiresAt: rotatedAt.Add(2 * 365 * 24 * time.Hour), LastRotatedAt: &rotatedAt, KeyserversPublished: map[string]string{}}
	encodedMetadata, err := encodePGPMetadata(metadata)
	if err != nil {
		removePGPStages(newPublicPath, newPrivatePath, newSignaturePath, rollbackPublicPath, rollbackPrivatePath, rollbackSignaturePath, rollbackSignatureAbsentPath)
		return err
	}
	if err := db.ReencryptPGPSecurityReports(ctx, func(body []byte) ([]byte, error) {
		plaintext, err := projectsecurity.DecryptProjectMessage(installationSecret, oldPrivate, body)
		if err != nil {
			return nil, err
		}
		return projectsecurity.EncryptArmoredToPublicKey(newPublic, plaintext)
	}, encodedMetadata); err != nil {
		removePGPStages(newPublicPath, newPrivatePath, newSignaturePath, rollbackPublicPath, rollbackPrivatePath, rollbackSignaturePath, rollbackSignatureAbsentPath)
		return err
	}
	// A second rotation replaces the previous retired key only after the report
	// re-encryption transaction commits, so a failed transaction preserves it.
	if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace previously retired project private key: %w", err)
	}
	if err := os.Rename(privatePath, oldPath); err != nil {
		return fmt.Errorf("retain previous project private key after report rotation: %w", err)
	}
	if err := os.Chtimes(oldPath, rotatedAt, rotatedAt); err != nil {
		return fmt.Errorf("timestamp retired project key: %w", err)
	}
	if err := os.Rename(newPublicPath, publicPath); err != nil {
		return fmt.Errorf("install rotated project public key: %w", err)
	}
	if err := os.Rename(newPrivatePath, privatePath); err != nil {
		return fmt.Errorf("install rotated project private key: %w", err)
	}
	if err := os.Rename(newSignaturePath, filepath.Join(securityDir, "pgp.pub.asc.sig")); err != nil {
		return fmt.Errorf("install rotated project key signature: %w", err)
	}
	if err := db.RecordAuditEventFromSource("security", "security.pgp_rotated", "cli", "", "pgp_key", metadata.Fingerprint, map[string]any{"fingerprint": metadata.Fingerprint}, true); err != nil {
		return fmt.Errorf("audit project key rotation: %w", err)
	}
	if err := cleanupPGPRollbackFiles(securityDir); err != nil {
		return err
	}
	if err := publishProjectKeyservers(ctx, cfg, securityDir, db); err != nil {
		return fmt.Errorf("project key rotated; keyserver publication is pending retry: %w", err)
	}
	return nil
}

func removePGPStages(paths ...string) {
	for _, path := range paths {
		_ = os.Remove(path)
	}
}

func recoverProjectPGPRotation(ctx context.Context, cfg *config.ServerConfig, securityDir string, db *database.DB, installationSecret []byte) error {
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	newPublicPath := publicPath + ".new"
	newPrivatePath := privatePath + ".new"
	newSignaturePath := filepath.Join(securityDir, "pgp.pub.asc.sig.new")
	rotationCommittedPath := filepath.Join(securityDir, ".pgp.rotation.committed")
	stagePublic, stagePublicErr := os.ReadFile(newPublicPath)
	if stagePublicErr != nil && !errors.Is(stagePublicErr, os.ErrNotExist) {
		return fmt.Errorf("read staged project public key: %w", stagePublicErr)
	}
	stagePrivate, stagePrivateErr := os.ReadFile(newPrivatePath)
	if stagePrivateErr != nil && !errors.Is(stagePrivateErr, os.ErrNotExist) {
		return fmt.Errorf("read staged project private key: %w", stagePrivateErr)
	}
	_, stageSignatureErr := os.Stat(newSignaturePath)
	if stageSignatureErr != nil && !errors.Is(stageSignatureErr, os.ErrNotExist) {
		return fmt.Errorf("inspect staged project key signature: %w", stageSignatureErr)
	}
	activePublic, activePublicErr := os.ReadFile(publicPath)
	if activePublicErr != nil && !errors.Is(activePublicErr, os.ErrNotExist) {
		return fmt.Errorf("read active project public key during recovery: %w", activePublicErr)
	}
	activePrivate, activePrivateErr := os.ReadFile(privatePath)
	if activePrivateErr != nil && !errors.Is(activePrivateErr, os.ErrNotExist) {
		return fmt.Errorf("read active project private key during recovery: %w", activePrivateErr)
	}
	if _, err := os.Stat(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect retired project private key during recovery: %w", err)
	}
	metadata, hasMetadata := loadPGPMetadata(db)
	newPublic := stagePublic
	if errors.Is(stagePublicErr, os.ErrNotExist) {
		newPublic = activePublic
	}
	newFingerprint := ""
	if len(newPublic) > 0 {
		var err error
		newFingerprint, err = projectPGPFingerprint(newPublic)
		if err != nil {
			return fmt.Errorf("read candidate project public key during recovery: %w", err)
		}
	}
	committed := hasMetadata && metadata.Fingerprint != "" && metadata.Fingerprint == newFingerprint
	_, markerErr := os.Stat(rotationCommittedPath)
	legacyCommitMarker := markerErr == nil
	if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		return fmt.Errorf("inspect legacy PGP rotation marker: %w", markerErr)
	}
	stagesPresent := !errors.Is(stagePublicErr, os.ErrNotExist) || !errors.Is(stagePrivateErr, os.ErrNotExist) || !errors.Is(stageSignatureErr, os.ErrNotExist)
	rollbackPublicPath := filepath.Join(securityDir, ".pgp.rollback.pub")
	rollbackPrivatePath := filepath.Join(securityDir, ".pgp.rollback.private")
	_, rollbackPublicErr := os.Stat(rollbackPublicPath)
	_, rollbackPrivateErr := os.Stat(rollbackPrivatePath)
	rollbackPresent := rollbackPublicErr == nil || rollbackPrivateErr == nil
	if rollbackPublicErr != nil && !errors.Is(rollbackPublicErr, os.ErrNotExist) {
		return fmt.Errorf("inspect rollback public key: %w", rollbackPublicErr)
	}
	if rollbackPrivateErr != nil && !errors.Is(rollbackPrivateErr, os.ErrNotExist) {
		return fmt.Errorf("inspect rollback private key: %w", rollbackPrivateErr)
	}
	if !stagesPresent && !rollbackPresent {
		return reconcileProjectPGPMetadata(securityDir, db)
	}
	if !committed && !stagesPresent && legacyCommitMarker {
		committed = true
	}
	if !committed {
		if err := restorePGPRollback(securityDir); err != nil {
			return err
		}
		removePGPStages(newPublicPath, newPrivatePath, newSignaturePath)
		if err := cleanupPGPRollbackFiles(securityDir); err != nil {
			return err
		}
		return nil
	}
	if len(newPublic) == 0 || newFingerprint == "" {
		return fmt.Errorf("rotated project public key is unavailable during recovery")
	}
	newPrivate := stagePrivate
	if errors.Is(stagePrivateErr, os.ErrNotExist) {
		newPrivate = activePrivate
	}
	if len(newPrivate) == 0 {
		return fmt.Errorf("rotated project private key is unavailable during recovery")
	}
	if activePrivateErr == nil && !bytes.Equal(activePrivate, newPrivate) {
		if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replace previously retired project key during recovery: %w", err)
		}
		if err := os.Rename(privatePath, oldPath); err != nil {
			return fmt.Errorf("retain previous project key during recovery: %w", err)
		}
	}
	if _, err := os.Stat(oldPath); err == nil {
		rotatedAt := metadata.CreatedAt.UTC()
		if metadata.LastRotatedAt != nil {
			rotatedAt = metadata.LastRotatedAt.UTC()
		}
		if rotatedAt.IsZero() {
			rotatedAt = time.Now().UTC()
		}
		if err := os.Chtimes(oldPath, rotatedAt, rotatedAt); err != nil {
			return fmt.Errorf("timestamp previous project key during recovery: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect previous project key during recovery: %w", err)
	}
	if !errors.Is(stagePublicErr, os.ErrNotExist) {
		if err := os.Rename(newPublicPath, publicPath); err != nil {
			return fmt.Errorf("finish rotated public key installation: %w", err)
		}
	}
	if !errors.Is(stagePrivateErr, os.ErrNotExist) {
		if err := os.Rename(newPrivatePath, privatePath); err != nil {
			return fmt.Errorf("finish rotated private key installation: %w", err)
		}
	}
	if _, err := os.Stat(newSignaturePath); err == nil {
		if err := os.Rename(newSignaturePath, filepath.Join(securityDir, "pgp.pub.asc.sig")); err != nil {
			return fmt.Errorf("finish rotated project key signature installation: %w", err)
		}
	}
	if err := reconcileProjectPGPMetadata(securityDir, db); err != nil {
		return err
	}
	if err := cleanupPGPRollbackFiles(securityDir); err != nil {
		return err
	}
	if err := publishProjectKeyservers(ctx, cfg, securityDir, db); err != nil {
		fmt.Fprintln(os.Stderr, i18n.T(cfg.Lang, "cli.pgp_publish_pending_warning", nil))
	}
	return nil
}

func cleanupPGPRollbackFiles(securityDir string) error {
	for _, name := range []string{".pgp.rollback.pub", ".pgp.rollback.private", ".pgp.rollback.signature", ".pgp.rollback.signature.absent"} {
		if err := os.Remove(filepath.Join(securityDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove PGP rotation rollback file %s: %w", name, err)
		}
	}
	if err := os.Remove(filepath.Join(securityDir, ".pgp.rotation.committed")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove completed PGP rotation marker: %w", err)
	}
	return nil
}

func restorePGPRollback(securityDir string) error {
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	signaturePath := filepath.Join(securityDir, "pgp.pub.asc.sig")
	rollbackPublicPath := filepath.Join(securityDir, ".pgp.rollback.pub")
	rollbackPrivatePath := filepath.Join(securityDir, ".pgp.rollback.private")
	rollbackSignaturePath := filepath.Join(securityDir, ".pgp.rollback.signature")
	rollbackSignatureAbsentPath := filepath.Join(securityDir, ".pgp.rollback.signature.absent")
	oldPublic, publicErr := os.ReadFile(rollbackPublicPath)
	oldPrivate, privateErr := os.ReadFile(rollbackPrivatePath)
	if errors.Is(publicErr, os.ErrNotExist) && errors.Is(privateErr, os.ErrNotExist) {
		return nil
	}
	if publicErr != nil || privateErr != nil {
		return fmt.Errorf("incomplete PGP rollback key pair: public=%v private=%v", publicErr, privateErr)
	}
	for _, restore := range []struct {
		path string
		data []byte
	}{{publicPath, oldPublic}, {privatePath, oldPrivate}} {
		temporary := restore.path + ".rollback"
		if err := writePrivateModeFile(temporary, restore.data); err != nil {
			return fmt.Errorf("stage restored project key: %w", err)
		}
		if err := os.Rename(temporary, restore.path); err != nil {
			_ = os.Remove(temporary)
			return fmt.Errorf("restore project key: %w", err)
		}
	}
	if signature, err := os.ReadFile(rollbackSignaturePath); err == nil {
		if err := writePrivateModeFile(signaturePath+".rollback", signature); err != nil {
			return fmt.Errorf("stage restored project key signature: %w", err)
		}
		if err := os.Rename(signaturePath+".rollback", signaturePath); err != nil {
			_ = os.Remove(signaturePath + ".rollback")
			return fmt.Errorf("restore project key signature: %w", err)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if _, markerErr := os.Stat(rollbackSignatureAbsentPath); markerErr == nil {
			if err := os.Remove(signaturePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove uncommitted project key signature: %w", err)
			}
		} else if !errors.Is(markerErr, os.ErrNotExist) {
			return fmt.Errorf("inspect project signature rollback marker: %w", markerErr)
		}
	} else {
		return fmt.Errorf("read project signature rollback: %w", err)
	}
	if err := os.Remove(filepath.Join(securityDir, "pgp.priv.old.asc.enc")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove uncommitted retired project key: %w", err)
	}
	return nil
}

func reconcileProjectPGPMetadata(securityDir string, db *database.DB) error {
	publicKey, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read active project public key: %w", err)
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil || len(entities) != 1 {
		return fmt.Errorf("active project public key is invalid")
	}
	fingerprint := projectsecurity.ProjectKeyFingerprint(entities[0])
	metadata, found := loadPGPMetadata(db)
	if found && metadata.Fingerprint == fingerprint {
		return nil
	}
	previousFingerprint := metadata.Fingerprint
	createdAt := entities[0].PrimaryKey.CreationTime.UTC()
	metadata.Fingerprint = fingerprint
	metadata.CreatedAt = createdAt
	metadata.ExpiresAt = createdAt.Add(2 * 365 * 24 * time.Hour)
	metadata.Revoked = false
	metadata.KeyserversPublished = map[string]string{}
	if found && previousFingerprint != "" && previousFingerprint != fingerprint {
		rotatedAt := time.Now().UTC()
		metadata.LastRotatedAt = &rotatedAt
	}
	return savePGPMetadata(db, metadata)
}

func projectPGPIdentity(cfg *config.ServerConfig) string {
	name := strings.TrimSpace(cfg.Server.Branding.Title)
	if name == "" {
		name = "Zipcodes"
	}
	contact := strings.TrimSpace(cfg.Server.Contact.Security.Email)
	if contact == "" {
		contact = "security@" + staticFQDN()
	}
	contact = strings.ReplaceAll(contact, "{fqdn}", staticFQDN())
	return name + " Security <" + contact + ">"
}

func writePGPFiles(publicPath string, publicKey []byte, privatePath string, encryptedPrivate []byte) error {
	publicStage := publicPath + ".new"
	privateStage := privatePath + ".new"
	_ = os.Remove(publicStage)
	_ = os.Remove(privateStage)
	if err := writePrivateModeFile(publicStage, publicKey); err != nil {
		return err
	}
	if err := writePrivateModeFile(privateStage, encryptedPrivate); err != nil {
		_ = os.Remove(publicStage)
		return err
	}
	if err := os.Rename(publicStage, publicPath); err != nil {
		_ = os.Remove(publicStage)
		_ = os.Remove(privateStage)
		return fmt.Errorf("install project public key: %w", err)
	}
	if err := os.Rename(privateStage, privatePath); err != nil {
		_ = os.Remove(publicPath)
		_ = os.Remove(privateStage)
		return fmt.Errorf("install project private key: %w", err)
	}
	return nil
}

func writePrivateModeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create private output file: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("secure private output file: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write private output file: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync private output file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close private output file: %w", err)
	}
	return nil
}

func savePGPMetadata(db *database.DB, metadata projectPGPMetadata) error {
	encoded, err := encodePGPMetadata(metadata)
	if err != nil {
		return err
	}
	return db.SetAppSecret("pgp.metadata", encoded)
}

func encodePGPMetadata(metadata projectPGPMetadata) (string, error) {
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("encode project key metadata: %w", err)
	}
	return base64.StdEncoding.EncodeToString(encoded), nil
}

func projectPGPFingerprint(publicKey []byte) (string, error) {
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil || len(entities) != 1 {
		return "", fmt.Errorf("active project public key is invalid")
	}
	return projectsecurity.ProjectKeyFingerprint(entities[0]), nil
}

func loadPGPMetadata(db *database.DB) (projectPGPMetadata, bool) {
	value, found, err := db.GetAppSecret("pgp.metadata")
	if err != nil || !found {
		return projectPGPMetadata{KeyserversPublished: map[string]string{}}, false
	}
	encoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return projectPGPMetadata{KeyserversPublished: map[string]string{}}, false
	}
	var metadata projectPGPMetadata
	if json.Unmarshal(encoded, &metadata) != nil {
		return projectPGPMetadata{KeyserversPublished: map[string]string{}}, false
	}
	return metadata, true
}

func projectPGPExportIdentity(cfg *config.ServerConfig) (string, error) {
	if !isElevatedAtStart() && (cfg == nil || cfg.Secrets.Unavailable || cfg.Secrets.InvalidToken || !config.ValidOperatorToken(cfg.Secrets.Server.Token)) {
		return "", errors.New("private-key export operator identity is unavailable")
	}
	operator, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("identify private-key export operator: %w", err)
	}
	return "uid:" + operator.Uid, nil
}

func operatorSourceIP() string {
	return "local"
}

func currentPGPOperatorName() (string, error) {
	operator, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("identify private-key export operator: %w", err)
	}
	if strings.TrimSpace(operator.Username) == "" {
		return "", fmt.Errorf("private-key export operator name is unavailable")
	}
	return operator.Username, nil
}

func pgpExportRateLimitKey(operatorIdentity string) string {
	digest := sha256.Sum256([]byte(operatorIdentity))
	return "pgp.private_exported_at." + hex.EncodeToString(digest[:])
}

func checkPGPExportRateLimit(db *database.DB, rateKey string) error {
	value, found, err := db.GetAppSecret(rateKey)
	if err != nil || !found {
		return err
	}
	last, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return fmt.Errorf("stored private key export timestamp is invalid")
	}
	if time.Since(last) < time.Hour {
		return fmt.Errorf("private key export is limited to once per hour")
	}
	return nil
}

func confirmPGPExport(operatorToken string, languages ...string) (string, error) {
	language := pgpLanguage(languages)
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", pgpTranslationError(i18n.T(language, "cli.pgp_export_tty_required", nil))
	}
	if !isElevatedAtStart() {
		fmt.Fprint(os.Stderr, i18n.T(language, "cli.security_operator_token_prompt", nil))
		provided, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("read operator token: %w", err)
		}
		if subtle.ConstantTimeCompare(provided, []byte(operatorToken)) != 1 {
			return "", pgpTranslationError(i18n.T(language, "cli.operator_token_invalid", nil))
		}
	}
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.pgp_export_confirm_prompt", nil))
	if err := confirmPGPExportPhrase(os.Stdin, language); err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.pgp_export_reason_prompt", nil))
	return readPGPExportReason(os.Stdin, language)
}

func confirmPGPExportPhrase(input io.Reader, languages ...string) error {
	language := pgpLanguage(languages)
	confirmation, err := readPGPConfirmationFrom(input)
	if err != nil {
		return err
	}
	if confirmation != "EXPORT PRIVATE KEY" {
		return pgpTranslationError(i18n.T(language, "cli.pgp_export_cancelled", nil))
	}
	return nil
}

func readPGPExportReason(input io.Reader, languages ...string) (string, error) {
	language := pgpLanguage(languages)
	reason, err := bufio.NewReader(input).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("read export reason: %w", err)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 1024 {
		return "", pgpTranslationError(i18n.T(language, "cli.pgp_export_reason_invalid", nil))
	}
	return reason, nil
}

func readPGPConfirmation() (string, error) {
	return readPGPConfirmationFrom(os.Stdin)
}

func confirmPGPImport(input io.Reader, languages ...string) error {
	language := pgpLanguage(languages)
	confirmation, err := readPGPConfirmationFrom(input)
	if err != nil {
		return err
	}
	if confirmation != "IMPORT KEY" {
		return pgpTranslationError(i18n.T(language, "cli.pgp_import_cancelled", nil))
	}
	return nil
}

func readPGPConfirmationFrom(input io.Reader) (string, error) {
	reader, ok := input.(*bufio.Reader)
	if !ok {
		reader = bufio.NewReader(io.LimitReader(input, 4097))
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("read confirmation: %w", err)
	}
	if len(line) > 4096 {
		return "", fmt.Errorf("confirmation is too long")
	}
	return strings.TrimSpace(line), nil
}

func pgpLanguage(languages []string) string {
	if len(languages) > 0 && languages[0] != "" {
		return languages[0]
	}
	return "en"
}

type keyserverAttemptState struct {
	Fingerprint string     `json:"fingerprint"`
	Attempts    int        `json:"attempts"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	FinalError  string     `json:"final_error,omitempty"`
}

func publishProjectKeyservers(ctx context.Context, cfg *config.ServerConfig, securityDir string, db *database.DB) error {
	metadata, found := loadPGPMetadata(db)
	if !found || metadata.Fingerprint == "" || metadata.Revoked {
		return fmt.Errorf("no active project PGP key is available")
	}
	publicKey, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc"))
	if err != nil {
		return fmt.Errorf("read project public key: %w", err)
	}
	statePath := filepath.Join(securityDir, "keyservers.state")
	state := make(map[string]keyserverAttemptState)
	if data, readErr := os.ReadFile(statePath); readErr == nil {
		if err := json.Unmarshal(data, &state); err != nil {
			return fmt.Errorf("parse keyserver retry state: %w", err)
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read keyserver retry state: %w", readErr)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	var failures []string
	now := time.Now().UTC()
	for _, configuredHost := range cfg.Web.Security.Keyservers {
		host := strings.ToLower(strings.TrimSpace(configuredHost))
		if !validKeyserverHost(host) {
			failures = append(failures, "invalid configured keyserver host")
			continue
		}
		previous, exists := state[host]
		if previous.Fingerprint != metadata.Fingerprint {
			previous = keyserverAttemptState{}
			exists = false
		}
		if exists && previous.Fingerprint == metadata.Fingerprint && previous.PublishedAt != nil {
			continue
		}
		if exists && previous.Fingerprint == metadata.Fingerprint && (previous.FinalError != "" || previous.Attempts >= 8) {
			continue
		}
		if exists && previous.Fingerprint == metadata.Fingerprint && previous.NextAttempt != nil && now.Before(*previous.NextAttempt) {
			continue
		}
		request, err := keyserverRequest(ctx, host, publicKey)
		var response *http.Response
		if err == nil {
			response, err = client.Do(request)
		}
		if err == nil {
			err = validateKeyserverResponse(host, response)
			_ = response.Body.Close()
		}
		if err == nil {
			publishedAt := time.Now().UTC()
			state[host] = keyserverAttemptState{Fingerprint: metadata.Fingerprint, Attempts: previous.Attempts + 1, PublishedAt: &publishedAt}
			if metadata.KeyserversPublished == nil {
				metadata.KeyserversPublished = make(map[string]string)
			}
			metadata.KeyserversPublished[host] = publishedAt.Format(time.RFC3339)
			continue
		}
		failure := keyserverAttemptState{Fingerprint: metadata.Fingerprint, Attempts: previous.Attempts + 1}
		if retryableKeyserverError(err) && failure.Attempts < 8 {
			next := now.Add(keyserverRetryDelay(failure.Attempts))
			failure.NextAttempt = &next
		} else {
			failure.FinalError = err.Error()
		}
		state[host] = failure
		failures = append(failures, host+": "+err.Error())
	}
	stateBytes, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode keyserver retry state: %w", err)
	}
	if err := writePrivateModeFile(statePath, append(stateBytes, '\n')); err != nil {
		return fmt.Errorf("persist keyserver retry state: %w", err)
	}
	if err := savePGPMetadata(db, metadata); err != nil {
		return fmt.Errorf("persist keyserver publication metadata: %w", err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("one or more project-key publications failed: %s", strings.Join(failures, "; "))
	}
	return nil
}

func validKeyserverHost(host string) bool {
	if host == "" || strings.ContainsAny(host, "/:@?#") {
		return false
	}
	parsed, err := url.Parse("https://" + host)
	return err == nil && parsed.Host == host && parsed.Hostname() != ""
}

func keyserverRequest(ctx context.Context, host string, publicKey []byte) (*http.Request, error) {
	if host == "keys.openpgp.org" {
		body, err := json.Marshal(map[string]string{"keytext": string(publicKey)})
		if err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://keys.openpgp.org/vks/v1/upload", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		return request, nil
	}
	form := url.Values{"keytext": {string(publicKey)}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/pks/add", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request, nil
}

func validateKeyserverResponse(host string, response *http.Response) error {
	if response.StatusCode == http.StatusOK && host == "keys.openpgp.org" {
		var payload struct {
			Fingerprint string `json:"key_fpr"`
			Status      string `json:"status"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, 16*1024)).Decode(&payload); err != nil || payload.Fingerprint == "" || payload.Status == "" {
			return fmt.Errorf("keyserver returned an invalid success response")
		}
		return nil
	}
	if response.StatusCode == http.StatusOK {
		return nil
	}
	return &keyserverHTTPError{status: response.StatusCode}
}

type keyserverHTTPError struct {
	status int
}

func (e *keyserverHTTPError) Error() string {
	return fmt.Sprintf("keyserver returned HTTP %d", e.status)
}

func retryableKeyserverError(err error) bool {
	var responseErr *keyserverHTTPError
	if errors.As(err, &responseErr) {
		return responseErr.status == http.StatusTooManyRequests || responseErr.status >= 500
	}
	return true
}

func keyserverRetryDelay(attempt int) time.Duration {
	delay := time.Minute
	for index := 1; index < attempt; index++ {
		delay *= 2
		if delay >= 6*time.Hour {
			return 6 * time.Hour
		}
	}
	if delay > 6*time.Hour {
		return 6 * time.Hour
	}
	return delay
}
