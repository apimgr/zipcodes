package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRepairStartupPathsAppliesRecursiveModesWithoutFollowingNestedLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission modes are not available on Windows")
	}
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	nestedBackupDir := filepath.Join(dataDir, "backup")
	backupDir := filepath.Join(root, "backup-target")
	backupLink := filepath.Join(root, "backup")
	logsDir := filepath.Join(root, "logs")
	for _, dir := range []string{
		filepath.Join(configDir, "server.d"), filepath.Join(dataDir, "db"), nestedBackupDir, backupDir,
		filepath.Join(backupDir, "nested"), filepath.Join(logsDir, "nested"),
	} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.d", "override.yml"), []byte("server: {}\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "db", "server.db"), []byte("db"), 0o666); err != nil {
		t.Fatal(err)
	}
	linkedTarget := filepath.Join(root, "external.db")
	if err := os.WriteFile(linkedTarget, []byte("external"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkedTarget, filepath.Join(dataDir, "db", "linked.db")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	backupFile := filepath.Join(backupDir, "nested", "archive.zip")
	if err := os.WriteFile(backupFile, []byte("archive"), 0o666); err != nil {
		t.Fatal(err)
	}
	nestedBackupFile := filepath.Join(nestedBackupDir, "archive.zip")
	if err := os.WriteFile(nestedBackupFile, []byte("nested archive"), 0o666); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "nested", "old.log")
	if err := os.WriteFile(logFile, []byte("log"), 0o666); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{
		filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "server.d", "override.yml"),
		filepath.Join(dataDir, "db", "server.db"), linkedTarget, backupFile, nestedBackupFile, logFile,
	} {
		if err := os.Chmod(file, 0o666); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(configDir, "server.d"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dataDir, "db"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backupDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(backupDir, "nested"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(nestedBackupDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logsDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(logsDir, "nested"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(backupDir, backupLink); err != nil {
		t.Fatal(err)
	}
	if err := repairStartupPaths([]startupRepairPath{
		{path: configDir}, {path: dataDir}, {path: logsDir, rootModeOnly: true}, {path: backupLink, backupOnly: true}, {path: nestedBackupDir, backupOnly: true},
	}, os.Getuid(), os.Getgid(), true); err != nil {
		t.Fatal(err)
	}
	assertMode := func(path string, mode os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("mode for %s = %04o, want %04o", path, got, mode)
		}
	}
	assertMode(filepath.Join(configDir, "server.d"), 0o700)
	assertMode(filepath.Join(configDir, "server.d", "override.yml"), 0o600)
	assertMode(filepath.Join(configDir, "server.yml"), 0o600)
	assertMode(filepath.Join(dataDir, "db"), 0o755)
	assertMode(filepath.Join(dataDir, "db", "server.db"), 0o644)
	assertMode(linkedTarget, 0o666)
	assertMode(backupDir, 0o755)
	assertMode(backupFile, 0o666)
	assertMode(nestedBackupDir, 0o755)
	assertMode(nestedBackupFile, 0o666)
	assertMode(logsDir, 0o755)
	assertMode(logFile, 0o666)
}

func TestRepairStartupPathsUsesUserModesRecursively(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission modes are not available on Windows")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	file := filepath.Join(dataDir, "nested", "file")
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("value"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := repairStartupPaths([]startupRepairPath{{path: dataDir}}, os.Getuid(), os.Getgid(), false); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dataDir: 0o700, filepath.Dir(file): 0o700, file: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode for %s = %04o, want %04o", path, got, want)
		}
	}
}

func TestRepairStartupPathsSecuresResolvedPrivateAssetLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission modes are not available on Windows")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	assetsTarget := filepath.Join(root, "external", "images")
	if err := os.MkdirAll(assetsTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(assetsTarget, "logo.svg")
	if err := os.WriteFile(asset, []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dataDir, "assets")
	if err := os.Symlink(assetsTarget, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := repairStartupPaths([]startupRepairPath{{path: assetsTarget, private: true}}, os.Getuid(), os.Getgid(), true); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{assetsTarget: 0o700, asset: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode for %s = %04o, want %04o", path, got, want)
		}
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("assets link info = %v, %v; want preserved symlink", info, err)
	}
}
