package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestApplyRetentionKeepsCalendarBucketsAndLatestDaily(t *testing.T) {
	directory := backupTestDir(t)
	names := []string{
		"zipcodes_backup_2024-01-01.tar.gz",
		"zipcodes_backup_2024-02-01.tar.gz",
		"zipcodes_backup_2024-01-07.tar.gz",
		"zipcodes_backup_2024-01-10.tar.gz",
		"zipcodes_backup_2024-01-08.tar.gz",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ApplyRetention(context.Background(), RetentionPolicy{
		ProjectName: "zipcodes", Directory: directory, MaxBackups: 1,
		KeepWeekly: 1, KeepMonthly: 1, KeepYearly: 1,
		Now: time.Date(2024, time.February, 2, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deleted) != 1 || result.Deleted[0] != "zipcodes_backup_2024-01-08.tar.gz" {
		t.Fatalf("deleted files = %#v", result.Deleted)
	}
	for _, name := range names[:4] {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			t.Errorf("retained backup %s is missing: %v", name, err)
		}
	}
}

func TestApplyRetentionEnforcesTotalSize(t *testing.T) {
	directory := backupTestDir(t)
	for _, name := range []string{"zipcodes_backup_2024-01-01.tar.gz", "zipcodes_backup_2024-01-02.tar.gz"} {
		if err := os.WriteFile(filepath.Join(directory, name), make([]byte, 8), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ApplyRetention(context.Background(), RetentionPolicy{ProjectName: "zipcodes", Directory: directory, MaxBackups: 5, MaxTotalSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deleted) != 1 || result.TotalBytes != 8 {
		t.Fatalf("retention result = %#v", result)
	}
}

func TestApplyRetentionUsesExclusiveCalendarCategories(t *testing.T) {
	directory := backupTestDir(t)
	names := []string{
		"zipcodes_backup_2023-01-01.tar.gz",
		"zipcodes_backup_2023-02-01.tar.gz",
		"zipcodes_backup_2023-01-08.tar.gz",
		"zipcodes_backup_2023-01-09.tar.gz",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ApplyRetention(context.Background(), RetentionPolicy{
		ProjectName: "zipcodes", Directory: directory, MaxBackups: 1,
		KeepWeekly: 1, KeepMonthly: 1, KeepYearly: 1,
		Now: time.Date(2023, time.February, 2, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			t.Errorf("category backup %s is missing: %v", name, err)
		}
	}
}

func TestApplyRetentionSendsDisabledCategoriesToDaily(t *testing.T) {
	directory := backupTestDir(t)
	names := []string{
		"zipcodes_backup_2023-12-31.tar.gz",
		"zipcodes_backup_2024-01-01.tar.gz",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ApplyRetention(context.Background(), RetentionPolicy{
		ProjectName: "zipcodes", Directory: directory, MaxBackups: 1,
		Now: time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, names[0])); !os.IsNotExist(err) {
		t.Fatalf("older daily backup should be removed, stat error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, names[1])); err != nil {
		t.Fatalf("January 1 backup should fill the daily slot: %v", err)
	}
}

func TestApplyRetentionClassifiesJanuaryFirstAsWeeklyWhenYearlyIsDisabled(t *testing.T) {
	directory := backupTestDir(t)
	names := []string{
		"zipcodes_backup_2022-12-30.tar.gz",
		"zipcodes_backup_2022-12-31.tar.gz",
		"zipcodes_backup_2023-01-01.tar.gz",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ApplyRetention(context.Background(), RetentionPolicy{
		ProjectName: "zipcodes", Directory: directory, MaxBackups: 1, KeepWeekly: 1,
		Now: time.Date(2023, time.January, 2, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, names[0])); err == nil {
		t.Fatal("oldest daily backup should be removed")
	}
	if _, err := os.Stat(filepath.Join(directory, names[1])); err != nil {
		t.Fatalf("newest daily backup should fill the daily slot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, names[2])); err != nil {
		t.Fatalf("January 1 backup should fill the weekly slot: %v", err)
	}
}

func TestApplyRetentionRemovesOnlyStaleIncompleteArtifacts(t *testing.T) {
	directory := backupTestDir(t)
	valid := filepath.Join(directory, "zipcodes_backup_2024-01-01.tar.gz")
	stale := filepath.Join(directory, ".backup-stale.tmp")
	fresh := filepath.Join(directory, ".backup-fresh.tmp")
	for _, path := range []string{valid, stale, fresh} {
		if err := os.WriteFile(path, []byte("backup"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(stale, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fresh, now.Add(-30*time.Minute), now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupIncomplete(context.Background(), directory, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0] != filepath.Base(stale) {
		t.Fatalf("deleted artifacts = %#v", result)
	}
	for _, path := range []string{valid, fresh} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("non-stale artifact %s is missing: %v", path, err)
		}
	}
}

func TestCleanupIncompleteLeavesValidBackupsUntouched(t *testing.T) {
	directory := backupTestDir(t)
	valid := filepath.Join(directory, "zipcodes_backup_2024-01-01.tar.gz")
	stale := filepath.Join(directory, ".backup-stale.tmp")
	for _, path := range []string{valid, stale} {
		if err := os.WriteFile(path, []byte("backup"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := CleanupIncomplete(context.Background(), directory, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != filepath.Base(stale) {
		t.Fatalf("removed artifacts = %#v", removed)
	}
	if _, err := os.Stat(valid); err != nil {
		t.Fatalf("valid backup was removed: %v", err)
	}
}

func TestApplyRetentionProtectsRollingIncrementalRestoreSetAndAuditsCap(t *testing.T) {
	root := backupTestDir(t)
	configDir, backupDir := filepath.Join(root, "config"), filepath.Join(root, "backups")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	createFull := func(name string) string {
		t.Helper()
		path, _, err := Create(context.Background(), Options{
			ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: name,
		})
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	base := createFull("zipcodes_backup_2024-01-01.tar.gz")
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8181\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateIncremental(context.Background(), Options{
		ProjectName: "zipcodes", BackupDir: backupDir, ConfigDir: configDir, Filename: "zipcodes-daily.tar.gz",
	}, filepath.Base(base)); err != nil {
		t.Fatal(err)
	}
	createFull("zipcodes_backup_2024-01-02.tar.gz")
	var warning string
	var capAudit bool
	result, err := ApplyRetention(context.Background(), RetentionPolicy{
		ProjectName: "zipcodes", Directory: backupDir, MaxBackups: 1, MaxTotalSize: 1,
		Warning: func(message string) { warning = message },
		Audit: func(event AuditEvent) {
			if event.Action == "backup.cap_exceeded_protected_restore_set" && event.Level == "warn" {
				capAudit = true
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"zipcodes_backup_2024-01-01.tar.gz", "zipcodes-daily.tar.gz"} {
		if _, err := os.Stat(filepath.Join(backupDir, name)); err != nil {
			t.Errorf("protected restore-set file %s was deleted: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(backupDir, "zipcodes_backup_2024-01-02.tar.gz")); !os.IsNotExist(err) {
		t.Errorf("unprotected full backup was not pruned, stat error = %v", err)
	}
	if warning == "" || !capAudit || result.RemainingCount != 2 {
		t.Errorf("cap warning/audit/remaining count = %q/%v/%d", warning, capAudit, result.RemainingCount)
	}
}
