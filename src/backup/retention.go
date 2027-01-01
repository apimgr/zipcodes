package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RetentionPolicy is the resolved retention configuration for one project.
type RetentionPolicy struct {
	ProjectName  string
	Directory    string
	MaxBackups   int
	KeepWeekly   int
	KeepMonthly  int
	KeepYearly   int
	MaxTotalSize int64
	Password     string
	Now          time.Time
	Audit        func(AuditEvent)
	Warning      func(string)
}

// RetentionResult reports files removed after a verified backup was created.
type RetentionResult struct {
	Deleted        []string
	TotalBytes     int64
	RemainingCount int
}

type retentionFile struct {
	path        string
	name        string
	date        time.Time
	size        int64
	incremental bool
	base        string
}

// ApplyRetention removes old project backups according to the configured policy.
// Call it only after the newly-created backup has passed verification.
func ApplyRetention(ctx context.Context, policy RetentionPolicy) (RetentionResult, error) {
	if policy.ProjectName == "" || !filepath.IsAbs(policy.Directory) {
		return RetentionResult{}, errors.New("retention requires a project name and absolute backup directory")
	}
	if policy.MaxBackups < 1 {
		policy.MaxBackups = 1
	}
	if policy.Now.IsZero() {
		policy.Now = time.Now()
	}
	policy.Now = policy.Now.UTC()
	removedTemporary, err := cleanupIncompleteBackups(ctx, policy.Directory, policy.Now.UTC())
	if err != nil {
		return RetentionResult{}, err
	}
	entries, err := os.ReadDir(policy.Directory)
	if err != nil {
		return RetentionResult{}, fmt.Errorf("read backup directory: %w", err)
	}
	files := make([]retentionFile, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return RetentionResult{}, err
		}
		if entry.IsDir() || !matchesBackupName(entry.Name(), policy.ProjectName) {
			continue
		}
		path := filepath.Join(policy.Directory, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			return RetentionResult{}, fmt.Errorf("inspect backup %s: %w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		file := retentionFile{path: path, name: entry.Name(), date: backupDate(entry.Name(), policy.ProjectName, info.ModTime()), size: info.Size()}
		if isIncrementalName(entry.Name(), policy.ProjectName) {
			base, err := retainedIncrementalBase(ctx, path, policy.Password)
			if err != nil {
				return RetentionResult{}, fmt.Errorf("inspect retained incremental %s: %w", entry.Name(), err)
			}
			file.incremental = true
			file.base = base
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].date.Equal(files[j].date) {
			return files[i].name < files[j].name
		}
		return files[i].date.After(files[j].date)
	})

	keep := make(map[string]bool)
	baseProtected := make(map[string]bool)
	for _, file := range files {
		if file.incremental {
			keep[file.name] = true
			baseProtected[file.base] = true
		}
	}
	markCategory := func(limit int, predicate func(time.Time) bool) {
		if limit <= 0 {
			return
		}
		kept := 0
		for _, file := range files {
			if file.incremental || !predicate(file.date) {
				continue
			}
			if kept < limit {
				keep[file.name] = true
				kept++
			}
		}
	}
	category := func(date time.Time) string {
		if policy.KeepYearly > 0 && date.Month() == time.January && date.Day() == 1 {
			return "yearly"
		}
		if policy.KeepMonthly > 0 && date.Day() == 1 {
			return "monthly"
		}
		if policy.KeepWeekly > 0 && date.Weekday() == time.Sunday {
			return "weekly"
		}
		return "daily"
	}
	markCategory(policy.KeepYearly, func(date time.Time) bool { return category(date) == "yearly" })
	markCategory(policy.KeepMonthly, func(date time.Time) bool { return category(date) == "monthly" })
	markCategory(policy.KeepWeekly, func(date time.Time) bool { return category(date) == "weekly" })
	dailyKept := 0
	for _, file := range files {
		if file.incremental || keep[file.name] || category(file.date) != "daily" {
			continue
		}
		if dailyKept < policy.MaxBackups {
			keep[file.name] = true
			dailyKept++
		}
	}
	for _, file := range files {
		if baseProtected[file.name] {
			keep[file.name] = true
		}
	}

	var total int64
	for _, file := range files {
		total += file.size
	}
	deleteSet := make(map[string]bool)
	deleteReason := make(map[string]string)
	for _, file := range files {
		if !keep[file.name] {
			deleteSet[file.name] = true
			deleteReason[file.name] = "retention policy"
			total -= file.size
		}
	}
	if policy.MaxTotalSize > 0 && total > policy.MaxTotalSize {
		oldest := append([]retentionFile(nil), files...)
		sort.Slice(oldest, func(i, j int) bool {
			if oldest[i].date.Equal(oldest[j].date) {
				return oldest[i].name < oldest[j].name
			}
			return oldest[i].date.Before(oldest[j].date)
		})
		for _, file := range oldest {
			if total <= policy.MaxTotalSize {
				break
			}
			if deleteSet[file.name] || file.incremental || baseProtected[file.name] {
				continue
			}
			deleteSet[file.name] = true
			deleteReason[file.name] = "max_total_size"
			total -= file.size
		}
		if total > policy.MaxTotalSize {
			message := "backup.cap_exceeded_protected_restore_set: protected full backups and rolling incrementals exceed max_total_size"
			if policy.Warning != nil {
				policy.Warning(message)
			}
			if policy.Audit != nil {
				policy.Audit(AuditEvent{Action: "backup.cap_exceeded_protected_restore_set", Level: "warn", SizeBytes: total, Reason: "protected restore sets exceed max_total_size"})
			}
		}
	}

	result := RetentionResult{Deleted: append([]string(nil), removedTemporary...), TotalBytes: total}
	for _, file := range files {
		if !deleteSet[file.name] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := os.Remove(file.path); err != nil {
			return result, fmt.Errorf("delete expired backup %s: %w", file.name, err)
		}
		result.Deleted = append(result.Deleted, file.name)
		result.RemainingCount = len(files) - (len(result.Deleted) - len(removedTemporary))
		if policy.Audit != nil {
			policy.Audit(AuditEvent{Action: "backup.deleted", Filename: file.name, Reason: deleteReason[file.name], RemainingCount: result.RemainingCount})
		}
	}
	result.RemainingCount = len(files) - (len(result.Deleted) - len(removedTemporary))
	if len(result.Deleted) > 0 && policy.Audit != nil {
		policy.Audit(AuditEvent{Action: "backup.retention_cleanup", Deleted: append([]string(nil), result.Deleted...), Reason: "retention policy", SizeBytes: result.TotalBytes, RemainingCount: result.RemainingCount})
	}
	return result, nil
}

func retainedIncrementalBase(ctx context.Context, filename, password string) (string, error) {
	archive, err := readBoundedFile(filename, normalizedLimits(Limits{}).MaxArchiveSize)
	if err != nil {
		return "", err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if bytes.HasPrefix(archive, []byte(encryptedTag)) {
		header, err := parseEncryptedArchiveHeader(archive)
		if err != nil {
			return "", err
		}
		if header.BaseBackup == "" {
			return "", errors.New("encrypted incremental is missing its base backup header")
		}
		return header.BaseBackup, nil
	}
	payload, err := readArchiveManifest(ctx, filename, password, Limits{})
	if err != nil {
		return "", err
	}
	if payload.Type != "incremental" || filepath.Base(payload.BaseBackup) != payload.BaseBackup {
		return "", errors.New("invalid incremental metadata")
	}
	return payload.BaseBackup, nil
}

// CheckDiskCapacity rejects a backup when free space is below twice the prior
// backup size or the volume usage exceeds the configured threshold.
func CheckDiskCapacity(freeBytes, usedPercent, thresholdPercent, previousBackupSize int64) error {
	if freeBytes < 0 || usedPercent < 0 || usedPercent > 100 || thresholdPercent < 0 || thresholdPercent > 100 || previousBackupSize < 0 {
		return errors.New("disk capacity values are outside their valid ranges")
	}
	if previousBackupSize > int64(^uint64(0)>>1)/2 {
		return errors.New("previous backup size is too large to calculate required free space")
	}
	if freeBytes < 2*previousBackupSize || usedPercent > thresholdPercent {
		return errors.New("backup skipped: insufficient free space or disk usage exceeds threshold")
	}
	return nil
}

func matchesBackupName(name, project string) bool {
	if strings.HasPrefix(name, project+"_backup_") {
		return strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc")
	}
	return strings.HasPrefix(name, project+"-") && (strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc"))
}

func isIncrementalName(name, project string) bool {
	return name == project+"-daily.tar.gz" || name == project+"-daily.tar.gz.enc" || name == project+"-hourly.tar.gz" || name == project+"-hourly.tar.gz.enc"
}

func backupDate(name, project string, fallback time.Time) time.Time {
	if !strings.HasPrefix(name, project+"_backup_") {
		return fallback
	}
	value := strings.TrimPrefix(name, project+"_backup_")
	value = strings.TrimSuffix(strings.TrimSuffix(value, ".enc"), ".tar.gz")
	for _, layout := range []string{"2006-01-02_150405", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed
		}
	}
	return fallback
}

func readArchiveManifest(ctx context.Context, filename, password string, limits Limits) (Manifest, error) {
	limits = normalizedLimits(limits)
	archive, err := readBoundedFile(filename, limits.MaxArchiveSize)
	if err != nil {
		return Manifest{}, err
	}
	payload, err := decodeArchive(ctx, archive, password, limits)
	if err != nil {
		return Manifest{}, err
	}
	return payload.manifest, nil
}
