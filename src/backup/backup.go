// Package backup creates and restores verified, portable application archives.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/ssl"
	"golang.org/x/crypto/argon2"
	"gopkg.in/yaml.v3"
)

const (
	manifestName    = "manifest.json"
	encryptedTag    = "BKUP1"
	manifestVersion = "1.0.0"
)

const (
	backupArgonMemory        = 64 * 1024
	backupArgonIterations    = 3
	backupArgonParallel      = 4
	backupArgonMemoryMin     = 8192
	backupArgonMemoryMax     = 65536
	backupArgonIterationsMin = 1
	backupArgonIterationsMax = 3
	backupArgonParallelMin   = 1
	backupArgonParallelMax   = 4
	backupKeyIDSize          = 8
	backupHeaderBaseMax      = 255
)

// Limits bounds untrusted archive processing. Zero values use the documented defaults.
type Limits struct {
	MaxArchiveSize  int64
	MaxExpandedSize int64
	MaxFiles        int
	MaxFileSize     int64
	MaxPathLength   int
}

// Options selects the files and destination for a full backup.
type Options struct {
	ProjectName            string
	AppVersion             string
	BackupDir              string
	Filename               string
	ConfigDir              string
	DataDir                string
	DatabasePath           string
	AppSecrets             map[string]string
	DatabaseSnapshot       func(context.Context, string) error
	DatabaseIntegrityCheck func(context.Context, []byte) error
	TLSFiles               map[string]string
	Audit                  func(AuditEvent)
	ComplianceEnabled      bool
	RemoteDatabase         bool
	DatabaseDriver         string
	Info                   func(string)
	Warning                func(string)
	IncludeSSL             bool
	IncludeData            bool
	Password               string
	CreatedBy              string
	Limits                 Limits
	fileMtimes             map[string]int64
}

// RestoreOptions describes the trusted local destinations for verified archive paths.
type RestoreOptions struct {
	ConfigDir                 string
	DataDir                   string
	DatabasePath              string
	Password                  string
	AppVersion                string
	PasswordPrompt            func() (string, error)
	NewBackupPassword         string
	NewBackupPasswordPrompt   func() (string, error)
	Authorization             RestoreAuthorization
	DatabaseIntegrityCheck    func(context.Context, []byte) error
	RestoreAppSecrets         func(map[string]string) error
	RemoteDatabase            bool
	SeedRemoteDatabaseIfEmpty func(context.Context, []byte) error
	RemoteKeyMaterialCheck    func(context.Context, map[string][]byte, map[string]string) (bool, string, error)
	Warning                   func(string)
	Audit                     func(AuditEvent)
	Limits                    Limits
}

// Manifest describes the archive payload and its integrity checks.
type Manifest struct {
	Version          string      `json:"version"`
	CreatedAt        time.Time   `json:"created_at"`
	CreatedBy        string      `json:"created_by"`
	AppVersion       string      `json:"app_version"`
	Contents         []string    `json:"contents"`
	SourceDriver     string      `json:"source_driver,omitempty"`
	Encrypted        bool        `json:"encrypted"`
	EncryptionMethod string      `json:"encryption_method,omitempty"`
	Checksum         string      `json:"sha256"`
	Type             string      `json:"type"`
	SnapshotAt       time.Time   `json:"snapshot_at"`
	BaseBackup       string      `json:"base_backup,omitempty"`
	BaseSHA256       string      `json:"base_sha256,omitempty"`
	Deleted          []string    `json:"deleted,omitempty"`
	Files            []FileEntry `json:"files"`
	VersionWarning   string      `json:"-"`
	RestartRequired  bool        `json:"-"`
}

// AuditEvent is a sanitized backup lifecycle event for the application audit log.
type AuditEvent struct {
	Action         string
	Level          string
	Filename       string
	SizeBytes      int64
	RemainingCount int
	Encrypted      bool
	Verified       bool
	Error          string
	Deleted        []string
	Reason         string
}

// FileEntry binds one archived regular file to its size and SHA-256 digest.
type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Mtime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
}

type archivePayload struct {
	manifest Manifest
	files    map[string][]byte
}

// Create writes a verified full backup atomically and returns its final path and manifest.
func Create(ctx context.Context, options Options) (string, Manifest, error) {
	options.Limits = normalizedLimits(options.Limits)
	options.fileMtimes = make(map[string]int64)
	if err := validateOptions(options); err != nil {
		return "", Manifest{}, err
	}
	if err := os.MkdirAll(options.BackupDir, 0o700); err != nil {
		return "", Manifest{}, fmt.Errorf("create backup directory: %w", err)
	}
	if err := os.Chmod(options.BackupDir, 0o700); err != nil {
		return "", Manifest{}, fmt.Errorf("secure backup directory: %w", err)
	}
	if _, err := cleanupIncompleteBackups(ctx, options.BackupDir, time.Now().UTC()); err != nil {
		return "", Manifest{}, err
	}
	files, err := collectFiles(ctx, options)
	if err != nil {
		return "", Manifest{}, err
	}
	if len(files)+1 > options.Limits.MaxFiles {
		return "", Manifest{}, restoreLimitError("max_files")
	}
	var expandedSize int64
	for _, contents := range files {
		size := int64(len(contents))
		if size > options.Limits.MaxFileSize {
			return "", Manifest{}, restoreLimitError("max_expanded_size")
		}
		expandedSize += size
		if expandedSize > options.Limits.MaxExpandedSize {
			return "", Manifest{}, restoreLimitError("max_expanded_size")
		}
	}
	manifest := buildManifest(files, options)
	return writeArchive(ctx, options, files, manifest)
}

// CreateIncremental creates a cumulative differential archive against a full backup.
func CreateIncremental(ctx context.Context, options Options, baseFilename string) (string, Manifest, error) {
	options.Limits = normalizedLimits(options.Limits)
	options.fileMtimes = make(map[string]int64)
	if err := validateOptions(options); err != nil {
		return "", Manifest{}, err
	}
	if err := os.MkdirAll(options.BackupDir, 0o700); err != nil {
		return "", Manifest{}, fmt.Errorf("create backup directory: %w", err)
	}
	if err := os.Chmod(options.BackupDir, 0o700); err != nil {
		return "", Manifest{}, fmt.Errorf("secure backup directory: %w", err)
	}
	if _, err := cleanupIncompleteBackups(ctx, options.BackupDir, time.Now().UTC()); err != nil {
		return "", Manifest{}, err
	}
	if filepath.Base(baseFilename) != baseFilename {
		return "", Manifest{}, errors.New("incremental base must be a filename in the backup directory")
	}
	basePath := filepath.Join(options.BackupDir, baseFilename)
	baseData, err := readBoundedFile(basePath, options.Limits.MaxArchiveSize)
	if err != nil {
		return "", Manifest{}, fmt.Errorf("read incremental base: %w", err)
	}
	base, err := decodeArchive(ctx, baseData, options.Password, options.Limits)
	if err != nil {
		return "", Manifest{}, fmt.Errorf("verify incremental base: %w", err)
	}
	if base.manifest.Type != "full" {
		return "", Manifest{}, errors.New("incremental base must be a full backup")
	}
	current, err := collectFiles(ctx, options)
	if err != nil {
		return "", Manifest{}, err
	}
	if len(current)+1 > options.Limits.MaxFiles {
		return "", Manifest{}, restoreLimitError("max_files")
	}
	var expandedSize int64
	for _, contents := range current {
		size := int64(len(contents))
		expandedSize += size
		if size > options.Limits.MaxFileSize || expandedSize > options.Limits.MaxExpandedSize {
			return "", Manifest{}, restoreLimitError("max_expanded_size")
		}
	}
	baseEntries := make(map[string]FileEntry, len(base.manifest.Files))
	for _, entry := range base.manifest.Files {
		baseEntries[entry.Path] = entry
	}
	changed := make(map[string][]byte)
	for name, contents := range current {
		old, exists := base.files[name]
		entry, hasMetadata := baseEntries[name]
		checksum := sha256.Sum256(contents)
		if !exists || !hasMetadata || entry.Size != int64(len(contents)) || entry.Mtime != options.fileMtimes[name] || entry.SHA256 != hex.EncodeToString(checksum[:]) || !bytes.Equal(contents, old) {
			changed[name] = contents
		}
	}
	deleted := make([]string, 0)
	for name := range base.files {
		if _, exists := current[name]; !exists {
			deleted = append(deleted, name)
		}
	}
	sort.Strings(deleted)
	manifest := buildManifest(changed, options)
	manifest.Type = "incremental"
	manifest.BaseBackup = baseFilename
	manifest.BaseSHA256 = base.manifest.Checksum
	manifest.Deleted = deleted
	manifest.Checksum = manifestChecksum(manifest)
	return writeArchive(ctx, options, changed, manifest)
}

func writeArchive(ctx context.Context, options Options, files map[string][]byte, manifest Manifest) (publishedPath string, publishedManifest Manifest, resultErr error) {
	defer func() {
		if resultErr != nil && options.Audit != nil {
			options.Audit(AuditEvent{Action: "backup.failed", Error: resultErr.Error()})
		}
	}()
	archive, err := encodeArchive(files, manifest)
	if err != nil {
		return "", Manifest{}, err
	}
	if options.Password != "" {
		archive, err = encryptArchive(archive, options.Password, manifest.BaseBackup)
		if err != nil {
			return "", Manifest{}, err
		}
		manifest.Encrypted = true
		manifest.EncryptionMethod = "AES-256-GCM/Argon2id"
	}
	if int64(len(archive)) > options.Limits.MaxArchiveSize {
		return "", Manifest{}, restoreLimitError("max_archive_size")
	}
	payload, err := decodeArchive(ctx, archive, options.Password, options.Limits)
	if err != nil {
		if options.Audit != nil {
			options.Audit(AuditEvent{Action: "backup.verification_failed", Filename: options.Filename, Encrypted: manifest.Encrypted, Error: err.Error()})
		}
		return "", Manifest{}, fmt.Errorf("verify new backup: %w", err)
	}
	if database, ok := payload.files["server.db"]; ok {
		if options.DatabaseIntegrityCheck == nil {
			err := errors.New("backup containing server.db requires a SQLite integrity checker")
			if options.Audit != nil {
				options.Audit(AuditEvent{Action: "backup.verification_failed", Filename: options.Filename, Encrypted: manifest.Encrypted, Error: err.Error()})
			}
			return "", Manifest{}, err
		}
		if err := options.DatabaseIntegrityCheck(ctx, database); err != nil {
			if options.Audit != nil {
				options.Audit(AuditEvent{Action: "backup.verification_failed", Filename: options.Filename, Encrypted: manifest.Encrypted, Error: err.Error()})
			}
			return "", Manifest{}, fmt.Errorf("verify backup database integrity: %w", err)
		}
	}
	filename := options.Filename
	if filename == "" {
		filename = fmt.Sprintf("%s_backup_%s.tar.gz", options.ProjectName, time.Now().UTC().Format("2006-01-02_150405"))
		if options.Password != "" {
			filename += ".enc"
		}
	}
	if filepath.Base(filename) != filename {
		return "", Manifest{}, errors.New("backup filename must be a basename")
	}
	stagedIncremental := manifest.Type == "incremental" && strings.HasPrefix(filename, ".backup-incremental-stage-") && strings.HasSuffix(filename, ".tmp")
	if !stagedIncremental && (options.Password == "" && !strings.HasSuffix(filename, ".tar.gz") || options.Password != "" && !strings.HasSuffix(filename, ".tar.gz.enc")) {
		return "", Manifest{}, errors.New("backup filename extension does not match encryption status")
	}
	target := filepath.Join(options.BackupDir, filename)
	temporary, err := os.CreateTemp(options.BackupDir, ".backup-*.tmp")
	if err != nil {
		return "", Manifest{}, fmt.Errorf("create temporary backup: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return "", Manifest{}, fmt.Errorf("secure temporary backup: %w", err)
	}
	if _, err := temporary.Write(archive); err != nil {
		_ = temporary.Close()
		return "", Manifest{}, fmt.Errorf("write backup: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return "", Manifest{}, fmt.Errorf("sync backup: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", Manifest{}, fmt.Errorf("close backup: %w", err)
	}
	if manifest.Type == "incremental" {
		if err := os.Rename(temporaryPath, target); err != nil {
			return "", Manifest{}, fmt.Errorf("publish incremental backup: %w", err)
		}
	} else {
		// Hard-link publication is atomic and fails if an immutable full-backup name already exists.
		if err := os.Link(temporaryPath, target); err != nil {
			return "", Manifest{}, fmt.Errorf("publish full backup without overwriting an existing file: %w", err)
		}
	}
	if options.Audit != nil {
		options.Audit(AuditEvent{Action: "backup.created", Filename: filename, SizeBytes: int64(len(archive)), Encrypted: manifest.Encrypted, Verified: true})
	}
	return target, manifest, nil
}

// Verify opens, decrypts if necessary, and fully checks an archive without changing files.
func Verify(ctx context.Context, filename, password string, limits Limits) (Manifest, error) {
	limits = normalizedLimits(limits)
	file, err := os.Open(filename)
	if err != nil {
		return Manifest{}, fmt.Errorf("open backup: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return Manifest{}, fmt.Errorf("stat backup: %w", err)
	}
	if info.Size() <= 0 || info.Size() > limits.MaxArchiveSize {
		return Manifest{}, restoreLimitError("max_archive_size")
	}
	archive, err := io.ReadAll(io.LimitReader(file, limits.MaxArchiveSize+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read backup: %w", err)
	}
	payload, err := decodeArchive(ctx, archive, password, limits)
	if err != nil {
		return Manifest{}, err
	}
	if payload.manifest.Type == "incremental" {
		if _, _, err := resolveIncremental(ctx, filepath.Dir(filename), payload, password, limits); err != nil {
			return Manifest{}, err
		}
	}
	return payload.manifest, nil
}

// Restore verifies the entire backup before atomically replacing any target files.
func Restore(ctx context.Context, filename string, options RestoreOptions) (Manifest, error) {
	if err := AuthorizeRestore(options.Authorization); err != nil {
		return Manifest{}, err
	}
	options.Limits = normalizedLimits(options.Limits)
	file, err := os.Open(filename)
	if err != nil {
		return Manifest{}, fmt.Errorf("open backup: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return Manifest{}, fmt.Errorf("stat backup: %w", err)
	}
	if info.Size() <= 0 || info.Size() > options.Limits.MaxArchiveSize {
		return Manifest{}, restoreLimitError("max_archive_size")
	}
	archive, err := io.ReadAll(io.LimitReader(file, options.Limits.MaxArchiveSize+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read backup: %w", err)
	}
	if bytes.HasPrefix(archive, []byte(encryptedTag)) && options.Password == "" && options.PasswordPrompt != nil {
		options.Password, err = options.PasswordPrompt()
		if err != nil {
			return Manifest{}, fmt.Errorf("read backup password: %w", err)
		}
	}
	payload, err := decodeArchive(ctx, archive, options.Password, options.Limits)
	if err != nil {
		return Manifest{}, err
	}
	archiveFiles := payload.files
	var deletedFiles []string
	if payload.manifest.Type == "incremental" {
		archiveFiles, deletedFiles, err = resolveIncremental(ctx, filepath.Dir(filename), payload, options.Password, options.Limits)
		if err != nil {
			return Manifest{}, err
		}
	}
	var appSecrets map[string]string
	if payload.manifest.Encrypted {
		if options.NewBackupPassword == "" && options.NewBackupPasswordPrompt != nil {
			options.NewBackupPassword, err = options.NewBackupPasswordPrompt()
			if err != nil {
				return Manifest{}, fmt.Errorf("read new scheduled-backup password: %w", err)
			}
		}
		if options.NewBackupPassword == "" {
			return Manifest{}, errors.New("new scheduled-backup password is required for encrypted restore")
		}
		secrets, ok := archiveFiles["secrets.yml"]
		if !ok {
			return Manifest{}, errors.New("encrypted restore has no secrets.yml for the scheduled-backup password")
		}
		archiveFiles["secrets.yml"], err = setRestoredBackupPassword(secrets, options.NewBackupPassword)
		if err != nil {
			return Manifest{}, err
		}
	}
	if encoded, ok := archiveFiles["app_secrets.json"]; ok {
		if err := json.Unmarshal(encoded, &appSecrets); err != nil || appSecrets == nil {
			return Manifest{}, errors.New("backup app_secrets.json is invalid")
		}
		delete(archiveFiles, "app_secrets.json")
		if options.RestoreAppSecrets == nil {
			return Manifest{}, errors.New("restore requires an app_secrets.json handler")
		}
	}
	if options.RemoteDatabase && options.RemoteKeyMaterialCheck != nil {
		matches, reason, err := options.RemoteKeyMaterialCheck(ctx, archiveFiles, appSecrets)
		if err != nil {
			return Manifest{}, fmt.Errorf("compare remote restore key material: %w", err)
		}
		if !matches {
			appSecrets = nil
			for name := range archiveFiles {
				if isPGPBackupPath(name) {
					delete(archiveFiles, name)
				}
			}
			keptDeletedFiles := deletedFiles[:0]
			for _, name := range deletedFiles {
				if !isPGPBackupPath(name) {
					keptDeletedFiles = append(keptDeletedFiles, name)
				}
			}
			deletedFiles = keptDeletedFiles
			if reason == "" {
				reason = "archived installation secret or PGP fingerprint differs from live remote key material"
			}
			message := "restore.key_material_kept: " + reason + "; live remote secrets and PGP files were preserved"
			if options.Warning != nil {
				options.Warning(message)
			}
			if options.Audit != nil {
				options.Audit(AuditEvent{Action: "restore.key_material_kept", Level: "warn", Reason: reason})
			}
		}
	}
	if database, ok := archiveFiles["server.db"]; ok {
		if options.DatabaseIntegrityCheck == nil {
			return Manifest{}, errors.New("restore requires a SQLite database integrity checker")
		}
		if err := options.DatabaseIntegrityCheck(ctx, database); err != nil {
			return Manifest{}, fmt.Errorf("restored database integrity check failed: %w", err)
		}
		if options.RemoteDatabase {
			if manifestCanSeedRemoteDatabase(payload.manifest) {
				if options.SeedRemoteDatabaseIfEmpty == nil {
					return Manifest{}, errors.New("restore requires a remote database seed handler")
				}
				if err := options.SeedRemoteDatabaseIfEmpty(ctx, database); err != nil {
					return Manifest{}, fmt.Errorf("seed empty remote database: %w", err)
				}
			}
			delete(archiveFiles, "server.db")
		}
	}
	files, err := mapRestoreTargets(archiveFiles, options)
	if err != nil {
		return Manifest{}, err
	}
	for _, name := range deletedFiles {
		targets, err := mapRestoreTargets(map[string][]byte{name: nil}, options)
		if err != nil {
			return Manifest{}, err
		}
		for target := range targets {
			files[target] = nil
		}
	}
	if err := installFilesAtomically(ctx, files); err != nil {
		return Manifest{}, err
	}
	if appSecrets != nil {
		if err := options.RestoreAppSecrets(appSecrets); err != nil {
			return Manifest{}, fmt.Errorf("restore application secrets: %w", err)
		}
	}
	manifest := payload.manifest
	if options.AppVersion != "" && manifest.AppVersion != "" && manifest.AppVersion != options.AppVersion {
		manifest.VersionWarning = fmt.Sprintf("backup application version %s differs from running version %s", manifest.AppVersion, options.AppVersion)
	}
	manifest.RestartRequired = true
	if options.Audit != nil {
		options.Audit(AuditEvent{Action: "backup.restored", Filename: filepath.Base(filename), Encrypted: manifest.Encrypted, Verified: true})
	}
	return manifest, nil
}

func setRestoredBackupPassword(contents []byte, password string) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return nil, errors.New("restored secrets.yml is invalid")
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("restored secrets.yml has no server settings")
	}
	root := document.Content[0]
	server := yamlMappingValue(root, "server")
	if server == nil {
		return nil, errors.New("restored secrets.yml has no server settings")
	}
	if server.Kind != yaml.MappingNode {
		return nil, errors.New("restored secrets.yml has invalid server settings")
	}
	security := yamlMappingValue(server, "security")
	if security == nil {
		return nil, errors.New("restored secrets.yml has no at-rest encryption key")
	}
	if security.Kind != yaml.MappingNode {
		return nil, errors.New("restored secrets.yml has invalid security settings")
	}
	keyValue := yamlMappingValue(security, "encryption_key")
	if keyValue == nil || keyValue.Kind != yaml.ScalarNode {
		return nil, errors.New("restored secrets.yml has no at-rest encryption key")
	}
	key, err := hex.DecodeString(keyValue.Value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("restored secrets.yml has an invalid at-rest encryption key")
	}
	encrypted, err := ssl.EncryptCredential(key, password)
	if err != nil {
		return nil, errors.New("could not encrypt the scheduled-backup password")
	}
	backupSettings := yamlMappingValue(root, "backup")
	if backupSettings == nil {
		backupSettings = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setYAMLMappingValue(root, "backup", backupSettings)
	} else if backupSettings.Kind != yaml.MappingNode {
		return nil, errors.New("restored secrets.yml has invalid backup settings")
	}
	encryption := yamlMappingValue(backupSettings, "encryption")
	if encryption == nil {
		encryption = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setYAMLMappingValue(backupSettings, "encryption", encryption)
	} else if encryption.Kind != yaml.MappingNode {
		return nil, errors.New("restored secrets.yml has invalid backup encryption settings")
	}
	setYAMLMappingValue(encryption, "password", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: encrypted})
	updated, err := yaml.Marshal(&document)
	if err != nil {
		return nil, errors.New("could not encode restored secrets.yml")
	}
	return updated, nil
}

func setYAMLMappingValue(mapping *yaml.Node, key string, value *yaml.Node) {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			mapping.Content[index+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func isPGPBackupPath(name string) bool {
	return filepath.ToSlash(filepath.Dir(name)) == "security" && strings.HasPrefix(filepath.Base(name), "pgp.")
}

func validateOptions(options Options) error {
	if options.ProjectName == "" || options.BackupDir == "" || options.ConfigDir == "" {
		return errors.New("project name, backup directory, and config directory are required")
	}
	if !filepath.IsAbs(options.BackupDir) || !filepath.IsAbs(options.ConfigDir) {
		return errors.New("backup and config directories must be absolute paths")
	}
	if options.RemoteDatabase && NormalizeSourceDriver(options.DatabaseDriver) == "" {
		return errors.New("remote backup requires a supported database driver")
	}
	if _, err := ValidateEncryptionPolicy(options.Password, options.ComplianceEnabled); err != nil {
		if options.Audit != nil {
			options.Audit(AuditEvent{Action: "backup.failed", Level: "warning", Error: err.Error()})
		}
		return err
	}
	if options.CreatedBy == "" {
		options.CreatedBy = "operator"
	}
	return nil
}

func normalizedLimits(limits Limits) Limits {
	if limits.MaxArchiveSize <= 0 {
		limits.MaxArchiveSize = int64(20) << 30
	}
	if limits.MaxExpandedSize <= 0 {
		limits.MaxExpandedSize = int64(50) << 30
	}
	if limits.MaxFiles <= 0 {
		limits.MaxFiles = 1000000
	}
	if limits.MaxFileSize <= 0 {
		limits.MaxFileSize = limits.MaxExpandedSize
	}
	if limits.MaxPathLength <= 0 {
		limits.MaxPathLength = 4096
	}
	return limits
}

func restoreLimitError(setting string) error {
	return fmt.Errorf("ERR_RESTORE_LIMIT: server.restore.%s exceeded", setting)
}

func cleanupIncompleteBackups(ctx context.Context, directory string, now time.Time) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read backup directory for incomplete files: %w", err)
	}
	removed := make([]string, 0)
	cutoff := now.Add(-time.Hour)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		name := entry.Name()
		incomplete := strings.HasPrefix(name, ".backup-") && strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".database-snapshot-") && strings.HasSuffix(name, ".db")
		if !incomplete || entry.IsDir() {
			continue
		}
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if err != nil {
			return removed, fmt.Errorf("inspect incomplete backup artifact %s: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("remove incomplete backup artifact %s: %w", name, err)
		}
		removed = append(removed, name)
	}
	return removed, nil
}

// CleanupIncomplete removes stale temporary artifacts without applying backup retention.
func CleanupIncomplete(ctx context.Context, directory string, now time.Time) ([]string, error) {
	if directory == "" || !filepath.IsAbs(directory) {
		return nil, errors.New("incomplete backup cleanup requires an absolute directory")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return cleanupIncompleteBackups(ctx, directory, now.UTC())
}

func collectFiles(ctx context.Context, options Options) (map[string][]byte, error) {
	files := make(map[string][]byte)
	if options.fileMtimes == nil {
		options.fileMtimes = make(map[string]int64)
	}
	secrets := options.AppSecrets
	if secrets == nil {
		secrets = map[string]string{}
	}
	encodedSecrets, err := json.Marshal(secrets)
	if err != nil {
		return nil, fmt.Errorf("encode application secrets: %w", err)
	}
	files["app_secrets.json"] = append(encodedSecrets, '\n')
	options.fileMtimes["app_secrets.json"] = 0
	dropInDir := projectpaths.ResolveConfigDropInDir(options.ConfigDir, false)
	configEntries := []struct{ source, archive string }{
		{filepath.Base(dropInDir), "server.d"}, {"secrets.yml", "secrets.yml"}, {"template", "template"},
	}
	for _, entry := range configEntries {
		if err := addPath(ctx, files, options.fileMtimes, options.ConfigDir, entry.source, entry.archive, options.Limits); err != nil {
			return nil, err
		}
		if entry.source == "secrets.yml" {
			contents, exists := files["secrets.yml"]
			if exists {
				sanitized, err := sanitizeBackupSecrets(contents)
				if err != nil {
					return nil, err
				}
				files["secrets.yml"] = sanitized
			}
		}
	}
	if options.DataDir != "" {
		assetsPath, err := projectpaths.ResolveAppFileTarget(filepath.Join(options.DataDir, "assets"))
		if err != nil {
			return nil, fmt.Errorf("resolve branding assets directory: %w", err)
		}
		if err := addBrandingAssets(ctx, files, options.fileMtimes, assetsPath, options.Limits); err != nil {
			return nil, err
		}
	}
	if err := addSecurityFiles(ctx, files, options.fileMtimes, filepath.Join(options.ConfigDir, "security"), options.Limits); err != nil {
		return nil, err
	}
	if err := addPath(ctx, files, options.fileMtimes, options.ConfigDir, "server.yml", "server.yml", options.Limits); err != nil {
		return nil, err
	}
	if !options.RemoteDatabase && options.DatabasePath != "" && options.DatabasePath != ":memory:" {
		if options.DatabaseSnapshot != nil {
			temporary, err := os.CreateTemp(options.BackupDir, ".database-snapshot-*.db")
			if err != nil {
				return nil, fmt.Errorf("create database snapshot path: %w", err)
			}
			snapshotPath := temporary.Name()
			defer func() { _ = os.Remove(snapshotPath) }()
			if err := temporary.Close(); err != nil {
				_ = os.Remove(snapshotPath)
				return nil, fmt.Errorf("close database snapshot path: %w", err)
			}
			if err := os.Remove(snapshotPath); err != nil {
				return nil, fmt.Errorf("prepare database snapshot path: %w", err)
			}
			if err := options.DatabaseSnapshot(ctx, snapshotPath); err != nil {
				return nil, err
			}
			if databaseInfo, err := os.Stat(options.DatabasePath); err == nil {
				if err := os.Chtimes(snapshotPath, databaseInfo.ModTime(), databaseInfo.ModTime()); err != nil {
					return nil, fmt.Errorf("preserve database snapshot modification time: %w", err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("inspect database snapshot source: %w", err)
			}
			if err := addFile(ctx, files, options.fileMtimes, snapshotPath, "server.db", options.Limits); err != nil {
				return nil, err
			}
		} else if err := addFile(ctx, files, options.fileMtimes, options.DatabasePath, "server.db", options.Limits); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if options.RemoteDatabase && options.Info != nil {
		driver := options.DatabaseDriver
		if driver == "" {
			driver = "remote"
		}
		options.Info(fmt.Sprintf("%s database is managed by its provider and is not included in the backup", driver))
	}
	if options.IncludeSSL {
		if err := addPath(ctx, files, options.fileMtimes, options.ConfigDir, "ssl", "ssl", options.Limits); err != nil {
			return nil, err
		}
	}
	for key, source := range options.TLSFiles {
		if source == "" {
			continue
		}
		if key != "cache_tls_ca" && key != "cache_tls_cert" && key != "cache_tls_key" && key != "server_ssl_cert" && key != "server_ssl_key" && key != "syslog_tls_ca" && key != "syslog_tls_cert" && key != "syslog_tls_key" {
			return nil, fmt.Errorf("unsupported TLS backup reference %q", key)
		}
		if key == "server_ssl_cert" || key == "server_ssl_key" {
			sslRoot, err := filepath.Abs(filepath.Join(options.ConfigDir, "ssl"))
			if err != nil {
				return nil, err
			}
			absolute, err := filepath.Abs(source)
			if err != nil {
				return nil, fmt.Errorf("resolve TLS source: %w", err)
			}
			relative, err := filepath.Rel(sslRoot, absolute)
			if err != nil {
				return nil, err
			}
			if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				kind := "cert"
				if key == "server_ssl_key" {
					kind = "key"
				}
				archiveName := filepath.ToSlash(filepath.Join("ssl-external", kind+"-"+filepath.Base(source)))
				if err := addFile(ctx, files, options.fileMtimes, source, archiveName, options.Limits); err != nil {
					return nil, err
				}
			}
			continue
		}
		if key == "syslog_tls_ca" || key == "syslog_tls_cert" || key == "syslog_tls_key" {
			sslRoot, err := filepath.Abs(filepath.Join(options.ConfigDir, "ssl"))
			if err != nil {
				return nil, err
			}
			rootInfo, err := os.Lstat(sslRoot)
			if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("syslog TLS directory is unavailable")
			}
			absolute, err := filepath.Abs(source)
			if err != nil {
				return nil, fmt.Errorf("resolve syslog TLS source: %w", err)
			}
			relative, err := filepath.Rel(sslRoot, absolute)
			if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("syslog TLS file %q must be inside config ssl directory", key)
			}
			fileInfo, err := os.Lstat(absolute)
			if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("syslog TLS file %q must be a regular file", key)
			}
			resolved, err := filepath.EvalSymlinks(absolute)
			if err != nil {
				return nil, fmt.Errorf("syslog TLS file %q is unavailable", key)
			}
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return nil, fmt.Errorf("syslog TLS file %q is unavailable", key)
			}
			resolvedRelative, err := filepath.Rel(sslRoot, resolved)
			if err != nil || resolvedRelative == ".." || strings.HasPrefix(resolvedRelative, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("syslog TLS file %q resolves outside config ssl directory", key)
			}
			if key == "syslog_tls_key" && fileInfo.Mode().Perm() != 0o600 {
				return nil, fmt.Errorf("syslog TLS client key must have mode 0600")
			}
			archiveName := filepath.ToSlash(filepath.Join("ssl", relative))
			if err := addFile(ctx, files, options.fileMtimes, source, archiveName, options.Limits); err != nil {
				return nil, err
			}
			continue
		}
		sslRoot, err := filepath.Abs(filepath.Join(options.ConfigDir, "ssl"))
		if err != nil {
			return nil, err
		}
		absolute, err := filepath.Abs(source)
		if err != nil {
			return nil, fmt.Errorf("resolve TLS source: %w", err)
		}
		relative, err := filepath.Rel(sslRoot, absolute)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("connection TLS file %q must be inside config ssl directory", key)
		}
		archiveName := filepath.ToSlash(filepath.Join("ssl", relative))
		if err := addFile(ctx, files, options.fileMtimes, source, archiveName, options.Limits); err != nil {
			return nil, err
		}
	}
	if options.IncludeData && options.DataDir != "" {
		if err := addDataFiles(ctx, files, options.fileMtimes, options.DataDir, options.DatabasePath, options.Limits); err != nil {
			return nil, err
		}
	}
	if _, ok := files["server.yml"]; !ok {
		return nil, errors.New("server.yml is required in every backup")
	}
	if len(files) == 0 {
		return nil, errors.New("backup contains no files")
	}
	return files, nil
}

func sanitizeBackupSecrets(contents []byte) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return nil, fmt.Errorf("parse secrets.yml for backup: %w", err)
	}
	if len(document.Content) == 0 {
		return contents, nil
	}
	root := document.Content[0]
	changed := false
	if server := yamlMappingValue(root, "server"); server != nil && server.Kind == yaml.MappingNode {
		for _, key := range []string{"token"} {
			if value := yamlMappingValue(server, key); value != nil && value.Value != "" {
				value.Value = ""
				changed = true
			}
		}
	}
	if backup := yamlMappingValue(root, "backup"); backup != nil && backup.Kind == yaml.MappingNode {
		if encryption := yamlMappingValue(backup, "encryption"); encryption != nil && encryption.Kind == yaml.MappingNode {
			if value := yamlMappingValue(encryption, "password"); value != nil && value.Value != "" {
				value.Value = ""
				changed = true
			}
		}
	}
	if !changed {
		return contents, nil
	}
	sanitized, err := yaml.Marshal(&document)
	if err != nil {
		return nil, fmt.Errorf("encode sanitized backup secrets.yml: %w", err)
	}
	return sanitized, nil
}

func addSecurityFiles(ctx context.Context, files map[string][]byte, mtimes map[string]int64, root string, limits Limits) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect backup security directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("backup security path must be a real directory")
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link in backup security directory %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		base := filepath.Base(name)
		if base == "pgp.priv.old.asc.enc" || base == ".pgp.rotation.committed" || strings.HasPrefix(base, ".pgp.rollback.") || strings.HasSuffix(base, ".new") || strings.HasSuffix(base, ".rollback") {
			return nil
		}
		return addFile(ctx, files, mtimes, path, filepath.ToSlash(filepath.Join("security", name)), limits)
	})
}

func addBrandingAssets(ctx context.Context, files map[string][]byte, mtimes map[string]int64, source string, limits Limits) error {
	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect branding assets directory %s: %w", source, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("branding assets path is not a directory: %s", source)
	}
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		resolved := path
		if entry.Type()&os.ModeSymlink != 0 {
			var err error
			resolved, err = projectpaths.ResolveAppFileTarget(path)
			if err != nil {
				return fmt.Errorf("resolve branding asset %s: %w", path, err)
			}
			info, err := os.Stat(resolved)
			if err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("branding asset symlink does not target a regular file: %s", path)
			}
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		return addFile(ctx, files, mtimes, resolved, filepath.ToSlash(filepath.Join("assets", relative)), limits)
	})
}

func addDataFiles(ctx context.Context, files map[string][]byte, mtimes map[string]int64, root, databasePath string, limits Limits) error {
	databaseArtifacts := make(map[string]struct{}, 4)
	if databasePath == "" || databasePath == ":memory:" {
		databasePath = filepath.Join(root, "db", "server.db")
	}
	if filepath.IsAbs(databasePath) {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			artifact, err := filepath.Abs(databasePath + suffix)
			if err == nil {
				databaseArtifacts[filepath.Clean(artifact)] = struct{}{}
			}
		}
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if relative == "assets" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if _, skip := databaseArtifacts[filepath.Clean(absolute)]; skip {
			return nil
		}
		return addFile(ctx, files, mtimes, path, filepath.ToSlash(filepath.Join("data", relative)), limits)
	})
}

func addPath(ctx context.Context, files map[string][]byte, mtimes map[string]int64, root, sourceRelative, archivePrefix string, limits Limits) error {
	source := filepath.Join(root, sourceRelative)
	resolved, err := projectpaths.ResolveAppFileTarget(source)
	if err != nil {
		return fmt.Errorf("resolve backup source %s: %w", source, err)
	}
	source = resolved
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect backup source %s: %w", source, err)
	}
	if info.IsDir() {
		return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				resolved, err := projectpaths.ResolveAppFileTarget(path)
				if err != nil {
					return fmt.Errorf("resolve backup source %s: %w", path, err)
				}
				info, err := os.Stat(resolved)
				if err != nil {
					return fmt.Errorf("inspect backup link target %s: %w", path, err)
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("backup source symlink does not target a regular file: %s", path)
				}
			}
			if entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(source, path)
			if err != nil {
				return err
			}
			archiveName := filepath.ToSlash(filepath.Join(archivePrefix, relative))
			if archivePrefix == "." {
				archiveName = filepath.ToSlash(relative)
			}
			return addFile(ctx, files, mtimes, path, archiveName, limits)
		})
	}
	return addFile(ctx, files, mtimes, source, filepath.ToSlash(archivePrefix), limits)
}

func addFile(ctx context.Context, files map[string][]byte, mtimes map[string]int64, source, archiveName string, limits Limits) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := safeArchivePath(archiveName); err != nil {
		return err
	}
	resolved, err := projectpaths.ResolveAppFileTarget(source)
	if err != nil {
		return fmt.Errorf("resolve backup source %s: %w", source, err)
	}
	source = resolved
	info, err := os.Lstat(source)
	if err != nil {
		return fmt.Errorf("inspect backup source %s: %w", source, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("backup source is not a regular file: %s", source)
	}
	if info.Size() > limits.MaxFileSize {
		return restoreLimitError("max_expanded_size")
	}
	contents, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("read backup source %s: %w", source, err)
	}
	files[archiveName] = contents
	mtimes[archiveName] = info.ModTime().Unix()
	return nil
}

func buildManifest(files map[string][]byte, options Options) Manifest {
	names := sortedNames(files)
	entries := make([]FileEntry, 0, len(names))
	for _, name := range names {
		checksum := sha256.Sum256(files[name])
		entries = append(entries, FileEntry{Path: name, Size: int64(len(files[name])), Mtime: options.fileMtimes[name], SHA256: hex.EncodeToString(checksum[:])})
	}
	now := time.Now().UTC()
	createdBy := options.CreatedBy
	if createdBy == "" {
		createdBy = "operator"
	}
	manifest := Manifest{Version: manifestVersion, CreatedAt: now, CreatedBy: createdBy, AppVersion: options.AppVersion, Contents: names, SourceDriver: sourceDriver(options), Encrypted: options.Password != "", Type: "full", SnapshotAt: now, Files: entries}
	if manifest.Encrypted {
		manifest.EncryptionMethod = "AES-256-GCM/Argon2id"
	}
	manifest.Checksum = manifestChecksum(manifest)
	return manifest
}

func sourceDriver(options Options) string {
	if !options.RemoteDatabase {
		return "sqlite"
	}
	return NormalizeSourceDriver(options.DatabaseDriver)
}

// NormalizeSourceDriver returns the stable manifest name for a database driver.
func NormalizeSourceDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "sqlite", "sqlite2", "sqlite3":
		return "sqlite"
	case "libsql", "turso":
		return "libsql"
	case "postgres", "postgresql", "pgsql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "mssql", "sqlserver":
		return "mssql"
	default:
		return ""
	}
}

func manifestCanSeedRemoteDatabase(manifest Manifest) bool {
	if manifest.SourceDriver == "" {
		return slices.Contains(manifest.Contents, "server.db")
	}
	return manifest.SourceDriver == "sqlite"
}

func encodeArchive(files map[string][]byte, manifest Manifest) ([]byte, error) {
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encode backup manifest: %w", err)
	}
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tarWriter := tar.NewWriter(gz)
	names := sortedNames(files)
	for _, name := range names {
		data := files[name]
		header := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: manifest.CreatedAt, Format: tar.FormatPAX}
		if err := tarWriter.WriteHeader(header); err != nil {
			return nil, fmt.Errorf("write backup entry header: %w", err)
		}
		if _, err := tarWriter.Write(data); err != nil {
			return nil, fmt.Errorf("write backup entry: %w", err)
		}
	}
	if err := tarWriter.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(manifestBytes)), Typeflag: tar.TypeReg, ModTime: manifest.CreatedAt, Format: tar.FormatPAX}); err != nil {
		return nil, fmt.Errorf("write manifest header: %w", err)
	}
	if _, err := tarWriter.Write(manifestBytes); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	if err := tarWriter.Close(); err != nil {
		return nil, fmt.Errorf("close backup tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("close backup gzip: %w", err)
	}
	return compressed.Bytes(), nil
}

type encryptedArchiveHeader struct {
	Raw        []byte
	Salt       []byte
	Memory     uint32
	Iterations uint32
	Parallel   uint32
	Nonce      []byte
	KeyID      []byte
	BaseBackup string
}

func encryptArchive(archive []byte, password, baseBackup string) ([]byte, error) {
	if password == "" {
		return nil, errors.New("backup encryption password is empty")
	}
	if len(baseBackup) > backupHeaderBaseMax || !utf8.ValidString(baseBackup) || (baseBackup != "" && (filepath.Base(baseBackup) != baseBackup || strings.ContainsAny(baseBackup, `\\/`))) {
		return nil, errors.New("backup base filename is invalid")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate backup salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, backupArgonIterations, backupArgonMemory, backupArgonParallel, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create backup cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create backup authenticator: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate backup nonce: %w", err)
	}
	header := make([]byte, 0, len(encryptedTag)+16+4+4+4+len(nonce)+backupKeyIDSize+2+len(baseBackup))
	header = append(header, []byte(encryptedTag)...)
	header = append(header, salt...)
	var parameter [12]byte
	binary.BigEndian.PutUint32(parameter[:4], backupArgonMemory)
	binary.BigEndian.PutUint32(parameter[4:8], backupArgonIterations)
	binary.BigEndian.PutUint32(parameter[8:], backupArgonParallel)
	header = append(header, parameter[:]...)
	header = append(header, nonce...)
	header = append(header, deriveBackupKeyID(key)...)
	var baseLength [2]byte
	binary.BigEndian.PutUint16(baseLength[:], uint16(len(baseBackup)))
	header = append(header, baseLength[:]...)
	header = append(header, baseBackup...)
	return aead.Seal(header, nonce, archive, header), nil
}

func decryptArchive(archive []byte, password string) ([]byte, error) {
	if !bytes.HasPrefix(archive, []byte(encryptedTag)) {
		return archive, nil
	}
	if password == "" {
		return nil, errors.New("encrypted backup requires a password")
	}
	header, err := parseEncryptedArchiveHeader(archive)
	if err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(password), header.Salt, header.Iterations, header.Memory, uint8(header.Parallel), 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create backup cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create backup authenticator: %w", err)
	}
	if !hmac.Equal(deriveBackupKeyID(key), header.KeyID) {
		return nil, errors.New("backup password is invalid or archive is corrupted")
	}
	plain, err := aead.Open(nil, header.Nonce, archive[len(header.Raw):], header.Raw)
	if err != nil {
		return nil, errors.New("backup password is invalid or archive is corrupted")
	}
	return plain, nil
}

func parseEncryptedArchiveHeader(archive []byte) (encryptedArchiveHeader, error) {
	var header encryptedArchiveHeader
	minimum := len(encryptedTag) + 16 + 4 + 4 + 4 + 12 + backupKeyIDSize + 2
	if len(archive) < minimum || !bytes.HasPrefix(archive, []byte(encryptedTag)) {
		return header, errors.New("invalid encrypted backup header")
	}
	position := len(encryptedTag)
	header.Salt = archive[position : position+16]
	position += 16
	header.Memory = binary.BigEndian.Uint32(archive[position : position+4])
	position += 4
	header.Iterations = binary.BigEndian.Uint32(archive[position : position+4])
	position += 4
	header.Parallel = binary.BigEndian.Uint32(archive[position : position+4])
	position += 4
	if header.Memory < backupArgonMemoryMin || header.Memory > backupArgonMemoryMax || header.Iterations < backupArgonIterationsMin || header.Iterations > backupArgonIterationsMax || header.Parallel < backupArgonParallelMin || header.Parallel > backupArgonParallelMax || header.Memory < 8*header.Parallel {
		return encryptedArchiveHeader{}, errors.New("invalid encrypted backup Argon2id parameters")
	}
	header.Nonce = archive[position : position+12]
	position += 12
	header.KeyID = archive[position : position+backupKeyIDSize]
	position += backupKeyIDSize
	for _, character := range header.KeyID {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return encryptedArchiveHeader{}, errors.New("invalid encrypted backup key ID")
		}
	}
	baseLength := int(binary.BigEndian.Uint16(archive[position : position+2]))
	position += 2
	if baseLength > backupHeaderBaseMax || len(archive) < position+baseLength+16 {
		return encryptedArchiveHeader{}, errors.New("invalid encrypted backup base filename length")
	}
	header.BaseBackup = string(archive[position : position+baseLength])
	if !utf8.ValidString(header.BaseBackup) || header.BaseBackup != "" && (filepath.Base(header.BaseBackup) != header.BaseBackup || strings.ContainsAny(header.BaseBackup, `\\/`)) {
		return encryptedArchiveHeader{}, errors.New("invalid encrypted backup base filename")
	}
	position += baseLength
	header.Raw = archive[:position]
	return header, nil
}

func deriveBackupKeyID(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("key-id"))
	return []byte(hex.EncodeToString(mac.Sum(nil)[:backupKeyIDSize/2]))
}

func readBoundedFile(filename string, maximum int64) ([]byte, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() <= 0 || info.Size() > maximum {
		return nil, restoreLimitError("max_archive_size")
	}
	return io.ReadAll(io.LimitReader(file, maximum+1))
}

func resolveIncremental(ctx context.Context, directory string, incremental archivePayload, password string, limits Limits) (map[string][]byte, []string, error) {
	manifest := incremental.manifest
	baseName, err := safeArchivePath(manifest.BaseBackup)
	if err != nil || filepath.Base(baseName) != baseName {
		return nil, nil, errors.New("ERR_BASE_MISSING: incremental base filename is invalid")
	}
	basePath := filepath.Join(directory, baseName)
	baseData, err := readBoundedFile(basePath, limits.MaxArchiveSize)
	if err != nil {
		return nil, nil, errors.New("ERR_BASE_MISSING: incremental base file is unavailable")
	}
	base, err := decodeArchive(ctx, baseData, password, limits)
	if err != nil || base.manifest.Type != "full" {
		return nil, nil, errors.New("ERR_BASE_CORRUPT: incremental base is not a valid full backup")
	}
	if base.manifest.Checksum != manifest.BaseSHA256 {
		return nil, nil, errors.New("ERR_BASE_CORRUPT: incremental base checksum does not match")
	}
	combined := make(map[string][]byte, len(base.files)+len(incremental.files))
	for name, data := range base.files {
		combined[name] = data
	}
	for _, name := range manifest.Deleted {
		if len(name) > limits.MaxPathLength {
			return nil, nil, restoreLimitError("max_path_length")
		}
		clean, err := safeArchivePath(name)
		if err != nil || clean == manifestName {
			return nil, nil, errors.New("incremental manifest contains an unsafe deleted path")
		}
		if _, exists := incremental.files[clean]; exists {
			return nil, nil, fmt.Errorf("incremental path %q is both changed and deleted", clean)
		}
		delete(combined, clean)
	}
	for name, data := range incremental.files {
		combined[name] = data
	}
	if _, exists := combined["server.yml"]; !exists {
		return nil, nil, errors.New("ERR_BASE_CORRUPT: combined incremental backup has no server.yml")
	}
	if len(combined) > limits.MaxFiles {
		return nil, nil, restoreLimitError("max_files")
	}
	var total int64
	for _, data := range combined {
		total += int64(len(data))
		if int64(len(data)) > limits.MaxFileSize || total > limits.MaxExpandedSize {
			return nil, nil, restoreLimitError("max_expanded_size")
		}
	}
	return combined, append([]string(nil), manifest.Deleted...), nil
}

func decodeArchive(ctx context.Context, archive []byte, password string, limits Limits) (archivePayload, error) {
	if int64(len(archive)) > limits.MaxArchiveSize {
		return archivePayload{}, restoreLimitError("max_archive_size")
	}
	compressed, err := decryptArchive(archive, password)
	if err != nil {
		return archivePayload{}, err
	}
	if len(compressed) == 0 {
		return archivePayload{}, errors.New("invalid backup format")
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return archivePayload{}, errors.New("invalid backup format")
	}
	defer func() { _ = gz.Close() }()
	tarReader := tar.NewReader(gz)
	files := make(map[string][]byte)
	var manifest Manifest
	var total int64
	count := 0
	for {
		if err := ctx.Err(); err != nil {
			return archivePayload{}, err
		}
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return archivePayload{}, fmt.Errorf("read backup archive: %w", err)
		}
		if len(header.Name) > limits.MaxPathLength {
			return archivePayload{}, restoreLimitError("max_path_length")
		}
		name, err := safeArchivePath(header.Name)
		if err != nil {
			return archivePayload{}, err
		}
		if header.Typeflag != tar.TypeReg {
			return archivePayload{}, errors.New("backup contains an unsupported file type")
		}
		if header.Size < 0 || header.Size > limits.MaxFileSize {
			return archivePayload{}, restoreLimitError("max_expanded_size")
		}
		count++
		if count > limits.MaxFiles {
			return archivePayload{}, restoreLimitError("max_files")
		}
		total += header.Size
		if total > limits.MaxExpandedSize {
			return archivePayload{}, restoreLimitError("max_expanded_size")
		}
		data, err := io.ReadAll(io.LimitReader(tarReader, limits.MaxFileSize+1))
		if err != nil || int64(len(data)) != header.Size {
			return archivePayload{}, errors.New("backup entry is truncated or unreadable")
		}
		if name == manifestName {
			if manifest.Version != "" {
				return archivePayload{}, errors.New("backup contains duplicate manifests")
			}
			if err := json.Unmarshal(data, &manifest); err != nil {
				return archivePayload{}, errors.New("backup manifest is invalid")
			}
			continue
		}
		if _, duplicate := files[name]; duplicate {
			return archivePayload{}, fmt.Errorf("backup contains duplicate path %q", name)
		}
		files[name] = data
	}
	if manifest.Version != manifestVersion || (manifest.Type != "full" && manifest.Type != "incremental") || !manifest.Encrypted && manifest.EncryptionMethod != "" || manifest.Encrypted && manifest.EncryptionMethod != "AES-256-GCM/Argon2id" {
		return archivePayload{}, errors.New("backup manifest version or encryption metadata is unsupported")
	}
	if manifest.Type == "full" {
		if manifest.BaseBackup != "" || manifest.BaseSHA256 != "" || len(manifest.Deleted) != 0 {
			return archivePayload{}, errors.New("full backup manifest contains incremental metadata")
		}
		if _, ok := files["server.yml"]; !ok {
			return archivePayload{}, errors.New("backup does not contain the required server.yml")
		}
	} else if manifest.BaseBackup == "" || manifest.BaseSHA256 == "" {
		return archivePayload{}, errors.New("incremental backup manifest is missing base metadata")
	}
	if len(manifest.BaseBackup) > limits.MaxPathLength {
		return archivePayload{}, restoreLimitError("max_path_length")
	}
	if manifest.Encrypted != bytes.HasPrefix(archive, []byte(encryptedTag)) {
		return archivePayload{}, errors.New("backup encryption metadata does not match the archive")
	}
	if manifest.Encrypted {
		header, err := parseEncryptedArchiveHeader(archive)
		if err != nil || header.BaseBackup != manifest.BaseBackup {
			return archivePayload{}, errors.New("backup incremental base metadata does not match the authenticated header")
		}
	}
	if err := verifyManifest(files, manifest); err != nil {
		return archivePayload{}, err
	}
	return archivePayload{manifest: manifest, files: files}, nil
}

func verifyManifest(files map[string][]byte, manifest Manifest) error {
	if manifest.SourceDriver != "" && NormalizeSourceDriver(manifest.SourceDriver) != manifest.SourceDriver {
		return errors.New("backup manifest contains an unsupported source driver")
	}
	if len(files) != len(manifest.Files) || len(files) != len(manifest.Contents) {
		return errors.New("backup manifest content list does not match archive")
	}
	seen := make(map[string]struct{}, len(manifest.Files))
	contentNames := make(map[string]struct{}, len(manifest.Contents))
	for _, name := range manifest.Contents {
		clean, err := safeArchivePath(name)
		if err != nil || clean == manifestName {
			return errors.New("backup manifest contains an unsafe content path")
		}
		if _, duplicate := contentNames[clean]; duplicate {
			return errors.New("backup manifest contains duplicate content paths")
		}
		contentNames[clean] = struct{}{}
	}
	for _, entry := range manifest.Files {
		name, err := safeArchivePath(entry.Path)
		if err != nil || name == manifestName {
			return errors.New("backup manifest contains an unsafe path")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("backup manifest contains duplicate file entries")
		}
		seen[name] = struct{}{}
		if _, listed := contentNames[name]; !listed {
			return fmt.Errorf("backup manifest content list omits %q", name)
		}
		data, exists := files[name]
		if !exists || int64(len(data)) != entry.Size {
			return fmt.Errorf("backup manifest is missing or misstates %q", name)
		}
		checksum := sha256.Sum256(data)
		if hex.EncodeToString(checksum[:]) != entry.SHA256 {
			return fmt.Errorf("backup checksum failed for %q", name)
		}
	}
	for name := range contentNames {
		if _, listed := seen[name]; !listed {
			return fmt.Errorf("backup manifest content list has no file entry for %q", name)
		}
	}
	if manifestChecksum(manifest) != manifest.Checksum {
		return errors.New("backup manifest checksum is invalid")
	}
	return nil
}

func manifestChecksum(manifest Manifest) string {
	entries := append([]FileEntry(nil), manifest.Files...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	var canonical strings.Builder
	for _, entry := range entries {
		canonical.WriteString(entry.SHA256 + "  " + entry.Path + "\n")
	}
	checksum := sha256.Sum256([]byte(canonical.String()))
	return hex.EncodeToString(checksum[:])
}

func mapRestoreTargets(files map[string][]byte, options RestoreOptions) (map[string][]byte, error) {
	if options.ConfigDir == "" || options.DataDir == "" {
		return nil, errors.New("restore config and data directories are required")
	}
	targets := make(map[string][]byte, len(files))
	var restoredCert, restoredKey string
	for name, data := range files {
		var target string
		resolveTarget := false
		switch {
		case name == "server.yml":
			target = filepath.Join(options.ConfigDir, "server.yml")
			resolveTarget = true
		case name == "server.db":
			databasePath := options.DatabasePath
			if databasePath == "" {
				databasePath = filepath.Join(options.DataDir, "db", "server.db")
			}
			target = databasePath
			resolveTarget = true
		case strings.HasPrefix(name, "server.d/"):
			target = filepath.Join(options.ConfigDir, filepath.FromSlash(name))
		case strings.HasPrefix(name, "yaml.d/"):
			target = filepath.Join(options.ConfigDir, "server.d", filepath.FromSlash(strings.TrimPrefix(name, "yaml.d/")))
		case strings.HasPrefix(name, "assets/"):
			assetsDirectory, err := projectpaths.ResolveAppFileTarget(filepath.Join(options.DataDir, "assets"))
			if err != nil {
				return nil, fmt.Errorf("resolve branding assets restore directory: %w", err)
			}
			target = filepath.Join(assetsDirectory, filepath.FromSlash(strings.TrimPrefix(name, "assets/")))
		case strings.HasPrefix(name, "template/") || strings.HasPrefix(name, "security/") || strings.HasPrefix(name, "ssl/") || name == "secrets.yml":
			target = filepath.Join(options.ConfigDir, filepath.FromSlash(name))
			resolveTarget = name == "secrets.yml"
		case strings.HasPrefix(name, "ssl-external/cert-"):
			target = filepath.Join(options.ConfigDir, "ssl", "external-cert-"+strings.TrimPrefix(name, "ssl-external/cert-"))
			restoredCert = target
		case strings.HasPrefix(name, "ssl-external/key-"):
			target = filepath.Join(options.ConfigDir, "ssl", "external-key-"+strings.TrimPrefix(name, "ssl-external/key-"))
			restoredKey = target
		case strings.HasPrefix(name, "data/"):
			target = filepath.Join(options.DataDir, filepath.FromSlash(strings.TrimPrefix(name, "data/")))
		default:
			return nil, fmt.Errorf("backup path %q is not a supported restore destination", name)
		}
		if resolveTarget {
			resolved, err := projectpaths.ResolveAppFileTarget(target)
			if err != nil {
				return nil, fmt.Errorf("resolve restore target %s: %w", target, err)
			}
			target = resolved
		}
		if !filepath.IsAbs(target) {
			return nil, errors.New("restore target directories must be absolute")
		}
		if _, duplicate := targets[target]; duplicate {
			return nil, fmt.Errorf("backup paths map to duplicate restore target %q", target)
		}
		targets[target] = data
	}
	if restoredCert != "" || restoredKey != "" {
		configPath, err := projectpaths.ResolveAppFileTarget(filepath.Join(options.ConfigDir, "server.yml"))
		if err != nil {
			return nil, fmt.Errorf("resolve server.yml restore target: %w", err)
		}
		config, ok := targets[configPath]
		if !ok {
			return nil, errors.New("backup external TLS files have no server.yml")
		}
		updated, err := rewriteServerTLSPaths(config, restoredCert, restoredKey)
		if err != nil {
			return nil, err
		}
		targets[configPath] = updated
	}
	return targets, nil
}

func rewriteServerTLSPaths(contents []byte, certPath, keyPath string) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return nil, fmt.Errorf("parse server.yml for external TLS restore: %w", err)
	}
	if len(document.Content) == 0 {
		return nil, errors.New("server.yml has no configuration document")
	}
	server := yamlMappingValue(document.Content[0], "server")
	ssl := yamlMappingValue(server, "ssl")
	if ssl == nil || ssl.Kind != yaml.MappingNode {
		return nil, errors.New("server.yml has no server.ssl mapping for external TLS files")
	}
	if certPath != "" {
		cert := yamlMappingValue(ssl, "cert")
		if cert == nil {
			return nil, errors.New("server.yml has no server.ssl.cert key for external certificate")
		}
		cert.Value = certPath
	}
	if keyPath != "" {
		key := yamlMappingValue(ssl, "key")
		if key == nil {
			return nil, errors.New("server.yml has no server.ssl.key key for external private key")
		}
		key.Value = keyPath
	}
	updated, err := yaml.Marshal(&document)
	if err != nil {
		return nil, fmt.Errorf("encode restored server.yml: %w", err)
	}
	return updated, nil
}

func yamlMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			return mapping.Content[index+1]
		}
	}
	return nil
}

type stagedFile struct {
	target    string
	stage     string
	prior     string
	data      []byte
	installed bool
	deleting  bool
}

func installFilesAtomically(ctx context.Context, files map[string][]byte) error {
	targets := make([]string, 0, len(files))
	for target := range files {
		if !filepath.IsAbs(target) || filepath.Clean(target) != target {
			return fmt.Errorf("unsafe restore target %q", target)
		}
		targets = append(targets, target)
	}
	sort.Strings(targets)
	staged := make([]stagedFile, 0, len(targets))
	createdDirectories := make([]string, 0)
	cleanup := func(rollback bool) {
		for _, item := range staged {
			if item.stage != "" {
				_ = os.Remove(item.stage)
			}
		}
		if rollback {
			for index := len(staged) - 1; index >= 0; index-- {
				item := staged[index]
				if item.prior != "" {
					if item.installed {
						_ = os.Remove(item.target)
					}
					_ = os.Rename(item.prior, item.target)
				} else if item.installed {
					_ = os.Remove(item.target)
				}
			}
		}
		for index := len(createdDirectories) - 1; index >= 0; index-- {
			_ = os.Remove(createdDirectories[index])
		}
	}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			cleanup(false)
			return err
		}
		parent := filepath.Dir(target)
		if err := rejectSymlinkParents(parent); err != nil {
			cleanup(false)
			return err
		}
		if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
			cleanup(false)
			return fmt.Errorf("restore destination is a symlink: %s", target)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanup(false)
			return fmt.Errorf("inspect restore destination: %w", err)
		}
		if files[target] == nil {
			staged = append(staged, stagedFile{target: target, deleting: true})
			continue
		}
		missing := missingParents(parent)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			cleanup(false)
			return fmt.Errorf("create restore destination: %w", err)
		}
		createdDirectories = append(createdDirectories, missing...)
		temporary, err := os.CreateTemp(parent, ".restore-*.tmp")
		if err != nil {
			cleanup(false)
			return fmt.Errorf("stage restored file: %w", err)
		}
		stage := temporary.Name()
		if err := temporary.Chmod(0o600); err != nil {
			_ = temporary.Close()
			staged = append(staged, stagedFile{stage: stage})
			cleanup(false)
			return fmt.Errorf("secure staged restore: %w", err)
		}
		if _, err := temporary.Write(files[target]); err != nil {
			_ = temporary.Close()
			staged = append(staged, stagedFile{stage: stage})
			cleanup(false)
			return fmt.Errorf("write staged restore: %w", err)
		}
		if err := temporary.Sync(); err != nil {
			_ = temporary.Close()
			staged = append(staged, stagedFile{stage: stage})
			cleanup(false)
			return fmt.Errorf("sync staged restore: %w", err)
		}
		if err := temporary.Close(); err != nil {
			staged = append(staged, stagedFile{stage: stage})
			cleanup(false)
			return fmt.Errorf("close staged restore: %w", err)
		}
		staged = append(staged, stagedFile{target: target, stage: stage, data: files[target]})
	}
	for index := range staged {
		item := &staged[index]
		if _, err := os.Lstat(item.target); err == nil {
			prior, err := os.CreateTemp(filepath.Dir(item.target), ".restore-prior-*.tmp")
			if err != nil {
				cleanup(true)
				return fmt.Errorf("prepare restore rollback: %w", err)
			}
			item.prior = prior.Name()
			if err := prior.Close(); err != nil {
				cleanup(true)
				return fmt.Errorf("close restore rollback file: %w", err)
			}
			if err := os.Remove(item.prior); err != nil {
				cleanup(true)
				return fmt.Errorf("prepare restore rollback path: %w", err)
			}
			if err := os.Rename(item.target, item.prior); err != nil {
				cleanup(true)
				return fmt.Errorf("preserve existing restore target: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			cleanup(true)
			return fmt.Errorf("inspect restore target: %w", err)
		}
		if item.deleting {
			item.installed = item.prior != ""
			continue
		}
		if err := os.Rename(item.stage, item.target); err != nil {
			cleanup(true)
			return fmt.Errorf("install restored file: %w", err)
		}
		item.stage = ""
		item.installed = true
	}
	for _, item := range staged {
		if item.prior != "" {
			_ = os.Remove(item.prior)
		}
	}
	return nil
}

// rejectSymlinkParents prevents a pre-existing directory symlink from redirecting
// an otherwise validated archive path outside its configured restore tree.
func rejectSymlinkParents(directory string) error {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("resolve restore destination: %w", err)
	}
	current := string(filepath.Separator)
	for _, component := range strings.Split(strings.TrimPrefix(absolute, current), string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect restore destination: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("restore destination contains a symbolic link: %s", current)
		}
	}
	return nil
}

func missingParents(directory string) []string {
	var missing []string
	for current := directory; current != filepath.Dir(current); current = filepath.Dir(current) {
		if _, err := os.Stat(current); err == nil {
			break
		}
		missing = append(missing, current)
	}
	return missing
}

func safeArchivePath(name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return "", errors.New("backup contains an unsafe path")
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(name)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != name {
		return "", fmt.Errorf("backup contains an unsafe path %q", name)
	}
	return clean, nil
}

func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
