package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestBackupDirectoryStateRoundTripsPrivately(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "primary")
	written := filepath.Join(root, "fallback")
	want := DirectoryState{Primary: primary, WrittenDirs: []string{written, primary}}
	if err := WriteDirectoryState(root, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDirectoryState(root)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("backup directory state = %+v, %v; want %+v", got, err, want)
	}
	info, err := os.Stat(filepath.Join(root, directoryStateName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup state mode = %v, %v; want 0600", info, err)
	}
}

func TestResolvePrimaryDirectoryUsesSavedDefaultOnly(t *testing.T) {
	dataDir := t.TempDir()
	saved := filepath.Join(dataDir, "saved-primary")
	if err := WriteDirectoryState(dataDir, DirectoryState{Primary: saved}); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolvePrimaryDirectory(dataDir, filepath.Join(dataDir, "new-default"), false); err != nil || got != saved {
		t.Fatalf("saved default primary = %q, %v; want %q", got, err, saved)
	}
	explicit := filepath.Join(dataDir, "operator-primary")
	if got, err := ResolvePrimaryDirectory(dataDir, explicit, true); err != nil || got != explicit {
		t.Fatalf("explicit primary = %q, %v; want %q", got, err, explicit)
	}
}

func TestSelectBackupDirectoryFallsBackAndRequiresPreviouslyWrittenMarker(t *testing.T) {
	dataDir := t.TempDir()
	primary := filepath.Join(dataDir, "primary")
	if err := os.WriteFile(primary, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(dataDir, "backup")
	target, usedFallback, err := SelectBackupDirectory(context.Background(), dataDir, primary, "zipcodes")
	if err != nil || !usedFallback || target != fallback {
		t.Fatalf("selected backup directory = %q, fallback=%t, err=%v", target, usedFallback, err)
	}
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RecordBackupDirectory(dataDir, primary, primary, "zipcodes"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(primary, ".zipcodes-backup")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	target, usedFallback, err = SelectBackupDirectory(context.Background(), dataDir, primary, "zipcodes")
	if err != nil || !usedFallback || target != fallback {
		t.Fatalf("unmarked previously-used primary selected as %q, fallback=%t, err=%v", target, usedFallback, err)
	}
}

func TestSyncFallbackBackupsVerifiesAndOrdersFullBeforeIncremental(t *testing.T) {
	root := t.TempDir()
	fallback := filepath.Join(root, "fallback")
	primary := filepath.Join(root, "primary")
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"zipcodes-daily.tar.gz", "zipcodes_backup_2026-12-01.tar.gz", "zipcodes-hourly.tar.gz.enc"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(fallback, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fallback, "other_backup_2026-12-01.tar.gz"), []byte("ignore"), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err := SyncFallbackBackups(context.Background(), fallback, primary, "zipcodes")
	if err != nil || copied != len(names) {
		t.Fatalf("synced %d files, err=%v; want %d", copied, err, len(names))
	}
	for _, name := range names {
		contents, err := os.ReadFile(filepath.Join(primary, name))
		if err != nil || string(contents) != name {
			t.Errorf("primary copy %s = %q, %v", name, contents, err)
		}
		if _, err := os.Stat(filepath.Join(fallback, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("synced fallback file %s remains: %v", name, err)
		}
	}
}

func TestSyncFallbackBackupsLeavesSourceOnFailedCopy(t *testing.T) {
	root := t.TempDir()
	fallback := filepath.Join(root, "fallback")
	primary := filepath.Join(root, "primary")
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "zipcodes_backup_2026-12-01.tar.gz"
	if err := os.WriteFile(filepath.Join(fallback, name), []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primary, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFallbackBackups(context.Background(), fallback, primary, "zipcodes"); err == nil {
		t.Fatal("sync into a non-directory primary succeeded")
	}
	if _, err := os.Stat(filepath.Join(fallback, name)); err != nil {
		t.Fatalf("source backup was removed after failed sync: %v", err)
	}
}

func TestSyncFallbackBackupsAtomicallyReplacesOlderDestination(t *testing.T) {
	root := t.TempDir()
	fallback := filepath.Join(root, "fallback")
	primary := filepath.Join(root, "primary")
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "zipcodes_backup_2026-12-01.tar.gz"
	source := filepath.Join(fallback, name)
	destination := filepath.Join(primary, name)
	if err := os.WriteFile(source, []byte("new verified backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("older backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-time.Hour)
	newer := time.Now()
	if err := os.Chtimes(destination, older, older); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(source, newer, newer); err != nil {
		t.Fatal(err)
	}
	copied, err := SyncFallbackBackups(context.Background(), fallback, primary, "zipcodes")
	if err != nil || copied != 1 {
		t.Fatalf("synced %d files, err=%v; want one replacement", copied, err)
	}
	contents, err := os.ReadFile(destination)
	if err != nil || string(contents) != "new verified backup" {
		t.Fatalf("primary contents = %q, %v; want newer backup", contents, err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("synced source remains: %v", err)
	}
}

func TestLatestFullPathChoosesNewestAcrossDirectories(t *testing.T) {
	root := t.TempDir()
	olderDir := filepath.Join(root, "older")
	newerDir := filepath.Join(root, "newer")
	for _, directory := range []string{olderDir, newerDir} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	older := filepath.Join(olderDir, "zipcodes_backup_2026-12-01.tar.gz")
	newer := filepath.Join(newerDir, "zipcodes_backup_2026-12-02.tar.gz")
	for _, name := range []string{older, newer} {
		if err := os.WriteFile(name, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LatestFullPath([]string{olderDir, newerDir}, "zipcodes")
	if err != nil || got != newer {
		t.Fatalf("latest full path = %q, %v; want %q", got, err, newer)
	}
}
