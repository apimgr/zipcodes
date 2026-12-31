package app

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolvedPrivateSymlinkTargetsReceiveStartupRepair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission repair is verified through mode bits")
	}
	root := t.TempDir()
	target := filepath.Join(root, "external-private")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(target, "secret")
	if err := os.WriteFile(file, []byte("private"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "private-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	managed, err := appendResolvedPrivateTargets(nil, []string{link})
	if err != nil {
		t.Fatalf("appendResolvedPrivateTargets() error = %v", err)
	}
	if len(managed) != 1 || managed[0].path != target || !managed[0].private {
		t.Fatalf("managed private target = %#v, want %s marked private", managed, target)
	}
	if err := repairStartupPaths(managed, os.Getuid(), os.Getgid(), false); err != nil {
		t.Fatalf("repairStartupPaths() error = %v", err)
	}
	for path, want := range map[string]os.FileMode{target: 0o700, file: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", path, got, want)
		}
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("startup replaced private directory symlink")
	}
}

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

func TestRepairStartupPathsRemovesSpecialPermissionBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not available on Windows")
	}
	root := t.TempDir()
	file := filepath.Join(root, "setuid-file")
	if err := os.WriteFile(file, []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700|os.ModeSetgid|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if err := repairStartupPaths([]startupRepairPath{{path: root}}, os.Getuid(), os.Getgid(), false); err != nil {
		t.Fatalf("repairStartupPaths() error = %v", err)
	}
	for path, want := range map[string]os.FileMode{root: 0o700, file: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := startupModeBits(info.Mode()); got != want {
			t.Errorf("mode for %s = %04o, want %04o", path, got, want)
		}
	}
}

func TestRepairStartupPathsWarnsAndContinuesWhenOwnershipCannotChange(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() != 0 {
		t.Skip("ownership repair failure simulation requires Unix root")
	}
	root := t.TempDir()
	file := filepath.Join(root, "settings.yml")
	if err := os.WriteFile(file, []byte("value: true\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(file, os.Getuid()+1, os.Getgid()); err != nil {
		t.Skipf("cannot set test ownership: %v", err)
	}
	oldChown := startupChown
	startupChown = func(*os.File, int, int) error { return errors.New("read-only target") }
	t.Cleanup(func() { startupChown = oldChown })
	var output bytes.Buffer
	oldOutput := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldOutput) })

	if err := repairStartupPaths([]startupRepairPath{{path: root}}, os.Getuid(), os.Getgid(), true); err != nil {
		t.Fatalf("unrepairable ownership stopped startup: %v", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("file mode = %04o, want 0644", info.Mode().Perm())
	}
	if !bytes.Contains(output.Bytes(), []byte("WARN could not repair startup path ownership "+file)) {
		t.Fatalf("ownership warning missing from %q", output.String())
	}
}

func TestRepairStartupEntryRejectsPathSwapBeforeChangingReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "managed.log")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	oldOpen := startupOpen
	startupOpen = func(openPath string) (*os.File, error) {
		if openPath == path {
			if err := os.Rename(path, path+".original"); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, []byte("replacement"), 0o644); err != nil {
				return nil, err
			}
		}
		return os.Open(openPath)
	}
	t.Cleanup(func() { startupOpen = oldOpen })
	if err := repairStartupEntry(path, info, os.Getuid(), os.Getgid(), false, true, false); err == nil {
		t.Fatal("path swap was not rejected")
	}
	replacement, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Mode().Perm() != 0o644 {
		t.Fatalf("replacement mode = %04o, want unchanged 0644", replacement.Mode().Perm())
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
