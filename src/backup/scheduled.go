package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// DailyOptions groups the snapshot, capacity, and retention inputs for the 02:00 task.
type DailyOptions struct {
	Backup             Options
	BaseFilename       string
	FreeBytes          int64
	DiskUsedPercent    int64
	DiskThreshold      int64
	PreviousBackupSize int64
	Retention          RetentionPolicy
	Now                time.Time
}

// DailyResult describes the verified artifacts produced by one scheduled run.
type DailyResult struct {
	FullPath        string
	IncrementalPath string
	Manifest        Manifest
	Retention       RetentionResult
}

// CreateDaily takes one source snapshot, verifies the cumulative daily incremental
// first, writes a full from the same captured files, then applies retention.
func CreateDaily(ctx context.Context, options DailyOptions) (DailyResult, error) {
	backupOptions := options.Backup
	backupOptions.Limits = normalizedLimits(backupOptions.Limits)
	backupOptions.fileMtimes = make(map[string]int64)
	if err := validateOptions(backupOptions); err != nil {
		return DailyResult{}, err
	}
	if err := CheckDiskCapacity(options.FreeBytes, options.DiskUsedPercent, options.DiskThreshold, options.PreviousBackupSize); err != nil {
		if backupOptions.Audit != nil {
			backupOptions.Audit(AuditEvent{Action: "backup.skipped_disk_full", Level: "error", Error: err.Error()})
		}
		return DailyResult{}, err
	}
	if err := os.MkdirAll(backupOptions.BackupDir, 0o700); err != nil {
		return DailyResult{}, fmt.Errorf("create backup directory: %w", err)
	}
	if err := os.Chmod(backupOptions.BackupDir, 0o700); err != nil {
		return DailyResult{}, fmt.Errorf("secure backup directory: %w", err)
	}
	cleanupAt := options.Now.UTC()
	if options.Now.IsZero() {
		cleanupAt = time.Now().UTC()
	}
	if _, err := cleanupIncompleteBackups(ctx, backupOptions.BackupDir, cleanupAt); err != nil {
		return DailyResult{}, err
	}
	baseFilename := options.BaseFilename
	forceTimestampedFull := false
	if baseFilename == "" {
		latestFilename, latestManifest, findErr := FindLatestFull(ctx, backupOptions.BackupDir, backupOptions.ProjectName, backupOptions.Password, backupOptions.Limits)
		if findErr != nil {
			candidate, candidateErr := newestFullFilename(backupOptions.BackupDir, backupOptions.ProjectName)
			if candidateErr != nil {
				return DailyResult{}, fmt.Errorf("find incremental base: %w", candidateErr)
			}
			if candidate == "" {
				return DailyResult{}, fmt.Errorf("find incremental base: %w", findErr)
			}
			archive, readErr := readBoundedFile(filepath.Join(backupOptions.BackupDir, candidate), backupOptions.Limits.MaxArchiveSize)
			header, headerErr := parseEncryptedArchiveHeader(archive)
			if readErr != nil || headerErr != nil {
				forceTimestampedFull = true
				if backupOptions.Warning != nil {
					backupOptions.Warning("daily backup skipped its incremental because the latest full backup has a corrupt encryption header")
				}
			} else {
				key := argon2.IDKey([]byte(backupOptions.Password), header.Salt, header.Iterations, header.Memory, uint8(header.Parallel), 32)
				if !hmac.Equal(deriveBackupKeyID(key), header.KeyID) {
					forceTimestampedFull = true
					if backupOptions.Info != nil {
						backupOptions.Info("backup encryption password changed; skipping the daily incremental and creating a new full backup")
					}
				} else {
					return DailyResult{}, fmt.Errorf("find incremental base: %w", findErr)
				}
			}
		} else if latestFilename != "" && latestManifest.Encrypted != (backupOptions.Password != "") {
			forceTimestampedFull = true
			if backupOptions.Info != nil {
				backupOptions.Info("backup encryption settings changed; skipping the daily incremental and creating a new full backup")
			}
		} else {
			baseFilename = latestFilename
		}
	}
	snapshotAt := options.Now.UTC()
	if options.Now.IsZero() {
		snapshotAt = time.Now().UTC()
	}
	files, err := collectFiles(ctx, backupOptions)
	if err != nil {
		return DailyResult{}, err
	}
	if err := validateSnapshotFiles(files, backupOptions.Limits); err != nil {
		return DailyResult{}, err
	}
	result := DailyResult{}
	var stagedIncrementalPath string
	defer func() {
		if stagedIncrementalPath != "" {
			_ = os.Remove(stagedIncrementalPath)
		}
	}()
	var finalIncrementalName string
	if baseFilename != "" {
		if filepath.Base(baseFilename) != baseFilename {
			return DailyResult{}, errors.New("incremental base must be a filename in the backup directory")
		}
		baseData, err := readBoundedFile(filepath.Join(backupOptions.BackupDir, baseFilename), backupOptions.Limits.MaxArchiveSize)
		if err != nil {
			return DailyResult{}, fmt.Errorf("read incremental base: %w", err)
		}
		base, err := decodeArchive(ctx, baseData, backupOptions.Password, backupOptions.Limits)
		if err != nil || base.manifest.Type != "full" {
			return DailyResult{}, errors.New("incremental base is not a valid full backup")
		}
		incrementalFiles, manifest := makeIncremental(files, base, baseFilename, backupOptions, snapshotAt)
		finalIncrementalName = scheduledIncrementalFilename(backupOptions.ProjectName+"-daily", backupOptions.Password)
		stage, stageErr := os.CreateTemp(backupOptions.BackupDir, ".backup-incremental-stage-*.tmp")
		if stageErr != nil {
			return DailyResult{}, fmt.Errorf("stage daily incremental: %w", stageErr)
		}
		stagedIncrementalPath = stage.Name()
		if closeErr := stage.Close(); closeErr != nil {
			return DailyResult{}, fmt.Errorf("close staged daily incremental: %w", closeErr)
		}
		stageName := filepath.Base(stagedIncrementalPath)
		originalAudit := backupOptions.Audit
		backupOptions.Audit = func(event AuditEvent) {
			if event.Action == "backup.created" && event.Filename == stageName {
				return
			}
			if event.Filename == stageName {
				event.Filename = finalIncrementalName
			}
			if originalAudit != nil {
				originalAudit(event)
			}
		}
		backupOptions.Filename = stageName
		_, _, err = writeArchive(ctx, backupOptions, incrementalFiles, manifest)
		backupOptions.Audit = originalAudit
		if err != nil {
			return DailyResult{}, fmt.Errorf("create staged daily incremental: %w", err)
		}
		if _, err := Verify(ctx, stagedIncrementalPath, backupOptions.Password, backupOptions.Limits); err != nil {
			if backupOptions.Audit != nil {
				backupOptions.Audit(AuditEvent{Action: "backup.verification_failed", Filename: finalIncrementalName, Encrypted: backupOptions.Password != "", Error: err.Error()})
			}
			return DailyResult{}, fmt.Errorf("verify daily incremental: %w", err)
		}
	}
	fullManifest := buildManifest(files, backupOptions)
	fullManifest.CreatedAt = snapshotAt
	fullManifest.SnapshotAt = snapshotAt
	fullManifest.Checksum = manifestChecksum(fullManifest)
	backupOptions.Filename, err = scheduledFullFilename(backupOptions.BackupDir, backupOptions.ProjectName+"_backup", snapshotAt, backupOptions.Password, forceTimestampedFull)
	if err != nil {
		return result, fmt.Errorf("choose daily full backup filename: %w", err)
	}
	result.FullPath, result.Manifest, err = writeArchive(ctx, backupOptions, files, fullManifest)
	if err != nil {
		if result.FullPath != "" {
			_ = os.Remove(result.FullPath)
		}
		return result, fmt.Errorf("create daily full backup: %w", err)
	}
	if _, err := Verify(ctx, result.FullPath, backupOptions.Password, backupOptions.Limits); err != nil {
		_ = os.Remove(result.FullPath)
		if backupOptions.Audit != nil {
			backupOptions.Audit(AuditEvent{Action: "backup.verification_failed", Filename: filepath.Base(result.FullPath), Encrypted: backupOptions.Password != "", Error: err.Error()})
		}
		return result, fmt.Errorf("verify daily full backup: %w", err)
	}
	if stagedIncrementalPath != "" {
		result.IncrementalPath = filepath.Join(backupOptions.BackupDir, finalIncrementalName)
		if err := os.Rename(stagedIncrementalPath, result.IncrementalPath); err != nil {
			result.IncrementalPath = ""
			return result, fmt.Errorf("publish verified daily incremental: %w", err)
		}
		stagedIncrementalPath = ""
		if backupOptions.Audit != nil {
			if info, statErr := os.Stat(result.IncrementalPath); statErr == nil {
				backupOptions.Audit(AuditEvent{Action: "backup.created", Filename: finalIncrementalName, SizeBytes: info.Size(), Encrypted: backupOptions.Password != "", Verified: true})
				backupOptions.Audit(AuditEvent{Action: "backup.daily_updated", Filename: finalIncrementalName, SizeBytes: info.Size(), Encrypted: backupOptions.Password != "", Verified: true})
			}
		}
		if err := removeAlternateIncremental(ctx, backupOptions, backupOptions.ProjectName+"-daily"); err != nil {
			return result, fmt.Errorf("replace previous daily incremental: %w", err)
		}
	}
	retention := options.Retention
	retention.ProjectName = backupOptions.ProjectName
	retention.Directory = backupOptions.BackupDir
	retention.Password = backupOptions.Password
	retention.Audit = backupOptions.Audit
	result.Retention, err = ApplyRetention(ctx, retention)
	if err != nil {
		return result, fmt.Errorf("apply backup retention: %w", err)
	}
	return result, nil
}

func newestFullFilename(directory, projectName string) (string, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read backup directory: %w", err)
	}
	type candidate struct {
		name string
		date string
		mod  time.Time
	}
	var candidates []candidate
	datePattern := regexp.MustCompile(`^` + regexp.QuoteMeta(projectName) + `_backup_(\d{4}-\d{2}-\d{2})(?:_\d{6})?\.tar\.gz(?:\.enc)?$`)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, projectName+"_backup_") || (!strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".tar.gz.enc")) {
			continue
		}
		info, err := os.Lstat(filepath.Join(directory, name))
		if err != nil {
			return "", fmt.Errorf("inspect full backup %s: %w", name, err)
		}
		matches := datePattern.FindStringSubmatch(name)
		if info.Mode().IsRegular() && len(matches) == 2 {
			if _, err := time.Parse("2006-01-02", matches[1]); err == nil {
				candidates = append(candidates, candidate{name: name, date: matches[1], mod: info.ModTime()})
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].date != candidates[j].date {
			return candidates[i].date > candidates[j].date
		}
		return candidates[i].mod.After(candidates[j].mod)
	})
	if len(candidates) == 0 {
		return "", nil
	}
	return candidates[0].name, nil
}

// LatestFullFilename selects by the canonical filename date and mtime rule without reading archive contents.
func LatestFullFilename(directory, projectName string) (string, error) {
	if projectName == "" || !filepath.IsAbs(directory) {
		return "", errors.New("full backup lookup requires a project name and absolute directory")
	}
	return newestFullFilename(directory, projectName)
}

func LatestFullPath(directories []string, projectName string) (string, error) {
	var latestPath, latestName string
	var latestInfo os.FileInfo
	for _, directory := range directories {
		name, err := LatestFullFilename(directory, projectName)
		if err != nil {
			return "", err
		}
		if name == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(directory, name))
		if err != nil {
			return "", err
		}
		if latestName == "" || fullBackupPathIsNewer(name, info, latestName, latestInfo, projectName) {
			latestPath, latestName, latestInfo = filepath.Join(directory, name), name, info
		}
	}
	return latestPath, nil
}

func fullBackupPathIsNewer(name string, info os.FileInfo, currentName string, currentInfo os.FileInfo, projectName string) bool {
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(projectName) + `_backup_(\d{4}-\d{2}-\d{2})`)
	date := pattern.FindStringSubmatch(name)
	currentDate := pattern.FindStringSubmatch(currentName)
	if len(date) == 2 && len(currentDate) == 2 && date[1] != currentDate[1] {
		return date[1] > currentDate[1]
	}
	return info.ModTime().After(currentInfo.ModTime())
}

// CreateHourly writes one cumulative hourly incremental against the selected full base.
func CreateHourly(ctx context.Context, options Options, baseFilename string) (string, Manifest, error) {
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
	if baseFilename == "" {
		var err error
		baseFilename, _, err = FindLatestFull(ctx, options.BackupDir, options.ProjectName, options.Password, options.Limits)
		if err != nil {
			return "", Manifest{}, err
		}
	}
	if baseFilename == "" {
		return "", Manifest{}, errors.New("no full backup exists for an hourly incremental")
	}
	finalName := scheduledIncrementalFilename(options.ProjectName+"-hourly", options.Password)
	stage, err := os.CreateTemp(options.BackupDir, ".backup-incremental-stage-*.tmp")
	if err != nil {
		return "", Manifest{}, err
	}
	stagePath := stage.Name()
	defer func() { _ = os.Remove(stagePath) }()
	if err := stage.Close(); err != nil {
		return "", Manifest{}, fmt.Errorf("close staged hourly incremental: %w", err)
	}
	stageName := filepath.Base(stagePath)
	originalAudit := options.Audit
	options.Audit = func(event AuditEvent) {
		if event.Action == "backup.created" && event.Filename == stageName {
			return
		}
		if event.Filename == stageName {
			event.Filename = finalName
		}
		if originalAudit != nil {
			originalAudit(event)
		}
	}
	options.Filename = stageName
	_, manifest, err := CreateIncremental(ctx, options, baseFilename)
	options.Audit = originalAudit
	if err != nil {
		return "", Manifest{}, err
	}
	if _, err := Verify(ctx, stagePath, options.Password, options.Limits); err != nil {
		if originalAudit != nil {
			originalAudit(AuditEvent{Action: "backup.verification_failed", Filename: finalName, Encrypted: options.Password != "", Error: err.Error()})
		}
		return "", Manifest{}, fmt.Errorf("verify hourly incremental: %w", err)
	}
	path := filepath.Join(options.BackupDir, finalName)
	if err := os.Rename(stagePath, path); err != nil {
		return "", Manifest{}, fmt.Errorf("publish verified hourly incremental: %w", err)
	}
	stagePath = ""
	if originalAudit != nil {
		if info, statErr := os.Stat(path); statErr == nil {
			originalAudit(AuditEvent{Action: "backup.created", Filename: finalName, SizeBytes: info.Size(), Encrypted: options.Password != "", Verified: true})
		}
	}
	if err := removeAlternateIncremental(ctx, options, options.ProjectName+"-hourly"); err != nil {
		return "", Manifest{}, fmt.Errorf("replace previous hourly incremental: %w", err)
	}
	return path, manifest, nil
}

func removeAlternateIncremental(ctx context.Context, options Options, prefix string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	currentExtension := ".tar.gz"
	if options.Password != "" {
		currentExtension += ".enc"
	}
	staleExtension := ".tar.gz"
	if currentExtension == ".tar.gz" {
		staleExtension += ".enc"
	}
	staleName := prefix + staleExtension
	stalePath := filepath.Join(options.BackupDir, staleName)
	info, err := os.Lstat(stalePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect previous incremental %s: %w", staleName, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("previous incremental %s is not a regular file", staleName)
	}
	if err := os.Remove(stalePath); err != nil {
		return fmt.Errorf("remove previous incremental %s: %w", staleName, err)
	}
	if options.Audit != nil {
		options.Audit(AuditEvent{Action: "backup.deleted", Filename: staleName, Reason: "replaced after new incremental verification"})
	}
	return nil
}

// FindLatestFull selects the newest full by filename date, breaking ties by modification time.
func FindLatestFull(ctx context.Context, directory, projectName, password string, limits Limits) (string, Manifest, error) {
	if projectName == "" || !filepath.IsAbs(directory) {
		return "", Manifest{}, errors.New("full backup lookup requires a project name and absolute directory")
	}
	if err := ctx.Err(); err != nil {
		return "", Manifest{}, err
	}
	latestName, err := newestFullFilename(directory, projectName)
	if err != nil || latestName == "" {
		return latestName, Manifest{}, err
	}
	manifest, err := readArchiveManifest(ctx, filepath.Join(directory, latestName), password, limits)
	if err != nil {
		return "", Manifest{}, fmt.Errorf("verify selected full backup %s: %w", latestName, err)
	}
	if manifest.Type != "full" {
		return "", Manifest{}, fmt.Errorf("selected backup %s is not a full backup", latestName)
	}
	return latestName, manifest, nil
}

func validateSnapshotFiles(files map[string][]byte, limits Limits) error {
	if len(files)+1 > limits.MaxFiles {
		return restoreLimitError("max_files")
	}
	if _, ok := files["server.yml"]; !ok {
		return errors.New("server.yml is required in every backup")
	}
	var total int64
	for _, contents := range files {
		size := int64(len(contents))
		total += size
		if size > limits.MaxFileSize || total > limits.MaxExpandedSize {
			return restoreLimitError("max_expanded_size")
		}
	}
	return nil
}

func makeIncremental(current map[string][]byte, base archivePayload, baseFilename string, options Options, snapshotAt time.Time) (map[string][]byte, Manifest) {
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
	manifest.CreatedAt = snapshotAt
	manifest.SnapshotAt = snapshotAt
	manifest.Type = "incremental"
	manifest.BaseBackup = baseFilename
	manifest.BaseSHA256 = base.manifest.Checksum
	manifest.Deleted = deleted
	manifest.Checksum = manifestChecksum(manifest)
	return changed, manifest
}

func scheduledFullFilename(directory, prefix string, timestamp time.Time, password string, forceTimestamped bool) (string, error) {
	extension := ".tar.gz"
	if password != "" {
		extension += ".enc"
	}
	if !forceTimestamped {
		filename := fmt.Sprintf("%s_%s%s", prefix, timestamp.UTC().Format("2006-01-02"), extension)
		if _, err := os.Lstat(filepath.Join(directory, filename)); errors.Is(err, os.ErrNotExist) {
			return filename, nil
		} else if err != nil {
			return "", err
		}
	}
	for offset := 0; offset < 86400; offset++ {
		filename := timestampedFilename(prefix, timestamp.Add(time.Duration(offset)*time.Second), password)
		if _, err := os.Lstat(filepath.Join(directory, filename)); errors.Is(err, os.ErrNotExist) {
			return filename, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("no unique full backup filename is available for this day")
}

func timestampedFilename(prefix string, timestamp time.Time, password string) string {
	extension := ".tar.gz"
	if password != "" {
		extension += ".enc"
	}
	return fmt.Sprintf("%s_%s%s", prefix, timestamp.UTC().Format("2006-01-02_150405"), extension)
}

func scheduledIncrementalFilename(prefix, password string) string {
	extension := ".tar.gz"
	if password != "" {
		extension += ".enc"
	}
	return prefix + extension
}
