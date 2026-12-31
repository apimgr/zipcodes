package paths

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveAppFileTarget(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "external", "nested")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(targetDir, "server.yml")
	if err := os.WriteFile(target, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "server.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if got, err := ResolveAppFileTarget(link); err != nil || got != target {
		t.Fatalf("ResolveAppFileTarget(existing link) = %q, %v; want %q", got, err, target)
	}

	danglingTarget := filepath.Join(targetDir, "missing.yml")
	danglingLink := filepath.Join(root, "dangling.yml")
	if err := os.Symlink(danglingTarget, danglingLink); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveAppFileTarget(danglingLink); err != nil || got != danglingTarget {
		t.Fatalf("ResolveAppFileTarget(dangling link) = %q, %v; want %q", got, err, danglingTarget)
	}
	if _, err := os.Lstat(danglingLink); err != nil {
		t.Fatalf("resolver removed dangling link: %v", err)
	}

	missing := filepath.Join(root, "new.yml")
	if got, err := ResolveAppFileTarget(missing); err != nil || got != missing {
		t.Fatalf("ResolveAppFileTarget(missing file) = %q, %v; want %q", got, err, missing)
	}
}

func TestResolveAppFileTargetRejectsSymlinkLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlink loops requires elevated privileges on Windows")
	}
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	if err := os.Symlink(second, first); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAppFileTarget(first); err == nil {
		t.Fatal("resolver accepted a symlink loop")
	}
}

func TestSecurePrivateFileReadOnlyFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix read-only mode fallback does not apply to Windows ACLs")
	}
	for _, test := range []struct {
		name     string
		mode     os.FileMode
		wantErr  bool
		wantWarn bool
	}{
		{name: "owner read only", mode: 0o400, wantWarn: true},
		{name: "group readable", mode: 0o644, wantErr: true},
		{name: "group writable", mode: 0o664, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte("server: {}\n"), test.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, test.mode); err != nil {
				t.Fatal(err)
			}
			warnings := 0
			err := securePrivateFileWith(path, false, func(*os.File) error {
				return errors.New("read-only mount")
			}, func(got string) {
				if got != path {
					t.Errorf("warning path = %s, want %s", got, path)
				}
				warnings++
			})
			if (err != nil) != test.wantErr {
				t.Fatalf("securePrivateFileWith() error = %v, wantErr %t", err, test.wantErr)
			}
			if (warnings > 0) != test.wantWarn {
				t.Fatalf("warnings = %d, wantWarn %t", warnings, test.wantWarn)
			}
		})
	}
}

func TestSecurePrivateFileRejectsWrongPathTypeBeforeRepair(t *testing.T) {
	path := t.TempDir()
	called := false
	err := securePrivateFileWith(path, false, func(*os.File) error {
		called = true
		return nil
	}, func(string) {})
	if err == nil {
		t.Fatal("private file validation accepted a directory")
	}
	if called {
		t.Fatal("private-file permission repair ran for a directory")
	}
}

func TestSecurePrivateFileFollowsRegularFileSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "config.yml")
	if err := os.WriteFile(target, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "server.yml")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	called := false
	if err := securePrivateFileWith(path, false, func(got *os.File) error {
		called = true
		if got.Name() != path {
			t.Errorf("secure file name = %s, want %s", got.Name(), path)
		}
		return nil
	}, func(string) {}); err != nil {
		t.Fatalf("securePrivateFileWith() error = %v", err)
	}
	if !called {
		t.Fatal("private-file permission repair did not run for a regular-file symlink")
	}
}

func TestSecurePrivateFileRepairUsesOpenedHandle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file mode repair is verified through the opened handle")
	}
	root := t.TempDir()
	path := filepath.Join(root, "server.yml")
	moved := filepath.Join(root, "opened-server.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	err := securePrivateFileWith(path, false, func(file *os.File) error {
		if err := os.Rename(path, moved); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte("replacement\n"), 0o644); err != nil {
			return err
		}
		return file.Chmod(0o600)
	}, func(string) {})
	if err != nil {
		t.Fatalf("securePrivateFileWith() error = %v", err)
	}
	openedInfo, err := os.Stat(moved)
	if err != nil {
		t.Fatal(err)
	}
	replacementInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if openedInfo.Mode().Perm() != 0o600 {
		t.Errorf("opened target mode = %04o, want 0600", openedInfo.Mode().Perm())
	}
	if replacementInfo.Mode().Perm() != 0o644 {
		t.Errorf("replacement mode = %04o, want 0644", replacementInfo.Mode().Perm())
	}
}

func TestSecurePrivateDirectoryRepairUsesOpenedHandle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory mode repair is verified through the opened handle")
	}
	root := t.TempDir()
	path := filepath.Join(root, "private")
	moved := filepath.Join(root, "opened-private")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	err := securePrivateDirectoryWith(path, false, func(file *os.File) error {
		if err := os.Rename(path, moved); err != nil {
			return err
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			return err
		}
		return file.Chmod(0o700)
	})
	if err != nil {
		t.Fatalf("securePrivateDirectoryWith() error = %v", err)
	}
	openedInfo, err := os.Stat(moved)
	if err != nil {
		t.Fatal(err)
	}
	replacementInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if openedInfo.Mode().Perm() != 0o700 {
		t.Errorf("opened directory mode = %04o, want 0700", openedInfo.Mode().Perm())
	}
	if replacementInfo.Mode().Perm() != 0o755 {
		t.Errorf("replacement directory mode = %04o, want 0755", replacementInfo.Mode().Perm())
	}
}

func TestSecurePrivateDirectoryRejectsWrongPathTypeBeforeRepair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := securePrivateDirectoryWith(path, false, func(*os.File) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("private-directory validation accepted a regular file")
	}
	if called {
		t.Fatal("private-directory repair ran for a regular file")
	}
}

func TestSecurePrivateDirectoryAllowsReadOnlyTargetOnlyWhenAlreadyPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows private ACL enforcement must succeed")
	}
	for _, test := range []struct {
		name    string
		mode    os.FileMode
		wantErr bool
	}{
		{name: "private mode", mode: 0o700},
		{name: "group accessible", mode: 0o750, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(path, test.mode); err != nil {
				t.Fatal(err)
			}
			warnings := 0
			err := securePrivateDirectoryWithWarning(path, false, func(*os.File) error {
				return os.ErrPermission
			}, func(got string) {
				if got != path {
					t.Errorf("warning path = %s, want %s", got, path)
				}
				warnings++
			})
			if (err != nil) != test.wantErr {
				t.Fatalf("securePrivateDirectoryWithWarning() error = %v, wantErr %t", err, test.wantErr)
			}
			wantWarnings := 1
			if test.wantErr {
				wantWarnings = 0
			}
			if warnings != wantWarnings {
				t.Fatalf("warnings = %d, want %d", warnings, wantWarnings)
			}
		})
	}
}

func TestUnsecurableDropInIsRejectedAndLogged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsafe.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warnings := 0
	err := secureDropInFileWith(path, func(file string) error {
		return securePrivateFileWith(file, false, func(*os.File) error {
			return errors.New("permission denied")
		}, func(string) {})
	}, func(got string) {
		if got != path {
			t.Errorf("warning path = %s, want %s", got, path)
		}
		warnings++
	})
	if err == nil {
		t.Fatal("unsecurable group/world-readable drop-in did not stop startup")
	}
	if warnings != 1 {
		t.Fatalf("warnings = %d, want 1", warnings)
	}
}

func TestSecureStartupPathsEnforcesPrivateModesBeforeUse(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(dropInDir, "local.yml")} {
		if err := os.WriteFile(file, []byte("server: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	privateDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(privateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privateDir, "key.pem"), []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SecureStartupPaths(configDir, dataDir, IsSystemMode(), "zipcodes"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, want := range map[string]os.FileMode{
		dropInDir:                              0o700,
		filepath.Join(dropInDir, "local.yml"):  0o600,
		filepath.Join(configDir, "server.yml"): 0o600,
		privateDir:                             0o700,
		filepath.Join(privateDir, "key.pem"):   0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", path, got, want)
		}
	}
}

func TestSecureStartupPathsReplacesRegularFilesAtOwnedDirectoryPaths(t *testing.T) {
	t.Run("config root", func(t *testing.T) {
		ownedRoot := t.TempDir()
		configDir := filepath.Join(ownedRoot, "config")
		dataDir := filepath.Join(ownedRoot, "data")
		if err := os.WriteFile(configDir, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := secureStartupPaths(configDir, dataDir, false, "zipcodes", []string{ownedRoot}); err != nil {
			t.Fatalf("startup did not repair owned config path: %v", err)
		}
		info, err := os.Stat(configDir)
		if err != nil || !info.IsDir() {
			t.Fatalf("config path = %v, %v; want directory", info, err)
		}
	})

	t.Run("nested private directory", func(t *testing.T) {
		ownedRoot := t.TempDir()
		configDir := filepath.Join(ownedRoot, "config")
		dataDir := filepath.Join(ownedRoot, "data")
		if err := os.Mkdir(configDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		privateDir := filepath.Join(configDir, "ssl")
		if err := os.WriteFile(privateDir, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := secureStartupPaths(configDir, dataDir, false, "zipcodes", []string{ownedRoot}); err != nil {
			t.Fatalf("startup did not repair owned private path: %v", err)
		}
		info, err := os.Stat(privateDir)
		if err != nil || !info.IsDir() {
			t.Fatalf("private path = %v, %v; want directory", info, err)
		}
	})
}

func TestSecureStartupPathsDoesNotReplaceExternalOrLinkedFiles(t *testing.T) {
	t.Run("external file", func(t *testing.T) {
		root := t.TempDir()
		configDir := filepath.Join(root, "external-config")
		dataDir := filepath.Join(root, "data")
		content := []byte("operator data")
		if err := os.WriteFile(configDir, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := secureStartupPaths(configDir, dataDir, false, "zipcodes", []string{filepath.Join(root, "owned")}); err == nil {
			t.Fatal("startup accepted a regular file at an external directory path")
		}
		got, err := os.ReadFile(configDir)
		if err != nil || string(got) != string(content) {
			t.Fatalf("external file content = %q, %v; want preserved", got, err)
		}
	})

	t.Run("symlink to file", func(t *testing.T) {
		root := t.TempDir()
		configDir := filepath.Join(root, "config")
		dataDir := filepath.Join(root, "data")
		if err := os.Mkdir(configDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "target")
		if err := os.WriteFile(target, []byte("operator data"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(configDir, "ssl")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		if err := secureStartupPaths(configDir, dataDir, false, "zipcodes", []string{root}); err == nil {
			t.Fatal("startup accepted a directory symlink to a regular file")
		}
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink path = %v, %v; want preserved link", info, err)
		}
	})
}

func TestSecureStartupPathsCoversEveryPrivateTree(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	directories := []string{
		filepath.Join(dataDir, "assets"), filepath.Join(configDir, "security"), filepath.Join(configDir, "ssl"),
		filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p"), filepath.Join(dataDir, "security"),
		filepath.Join(dataDir, "tor", "site"), filepath.Join(dataDir, "i2p", "site"),
	}
	for _, directory := range directories {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "private.dat"), []byte("private"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configFile, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SecureStartupPaths(configDir, dataDir, IsSystemMode(), "zipcodes"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, directory := range directories {
		for path, want := range map[string]os.FileMode{directory: 0o700, filepath.Join(directory, "private.dat"): 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s mode = %04o, want %04o", path, got, want)
			}
		}
	}
	info, err := os.Stat(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("server.yml mode = %04o, want 0600", got)
	}
}

func TestSecureStartupPathsCreatesDanglingDropInDirectoryTarget(t *testing.T) {
	configDir := t.TempDir()
	targetDir := filepath.Join(t.TempDir(), "server.d")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Symlink(targetDir, dropInDir); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, t.TempDir(), IsSystemMode(), "zipcodes"); err != nil {
		t.Fatalf("SecureStartupPaths rejected a dangling drop-in directory link: %v", err)
	}
	info, err := os.Stat(targetDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("drop-in target = %v, error = %v; want created directory", info, err)
	}
	linkInfo, err := os.Lstat(dropInDir)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("drop-in path = %v, error = %v; want original link", linkInfo, err)
	}
}

func TestSecureStartupPathsCreatesDanglingBrandingAssetsTarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "external", "assets")
	link := filepath.Join(dataDir, "assets")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, dataDir, false, "zipcodes"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("dangling branding target info = %v, %v; want private directory", info, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("branding link info = %v, %v; want preserved symlink", info, err)
	}
}

func TestSecureStartupPathsSkipsUnresolvableOptionalBrandingAssets(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	for _, directory := range []string{configDir, dataDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first := filepath.Join(dataDir, "assets")
	second := filepath.Join(root, "assets-loop")
	if err := os.Symlink(second, first); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(first, second); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousOutput) })
	if err := SecureStartupPaths(configDir, dataDir, false, "zipcodes"); err != nil {
		t.Fatalf("unresolvable optional branding assets stopped startup path enforcement: %v", err)
	}
	if !strings.Contains(logs.String(), "WARN optional branding assets path "+first) {
		t.Fatalf("unresolvable optional branding assets warning = %q; want path %q", logs.String(), first)
	}
	info, err := os.Lstat(first)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unresolvable branding path info = %v, %v; want preserved symlink", info, err)
	}
}

func TestSecureStartupPathsLeavesDanglingConfigFileLinkForCreation(t *testing.T) {
	configDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "server.yml")
	link := filepath.Join(configDir, "server.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, t.TempDir(), IsSystemMode(), "zipcodes"); err != nil {
		t.Fatalf("SecureStartupPaths rejected a dangling config file link: %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("startup removed dangling config link: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("startup created config file before the app writes it: %v", err)
	}
}

func TestSecureStartupPathsIgnoresExternalDropInSymlinks(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside.yml")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dropInDir, "linked.yml")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, filepath.Join(root, "data"), IsSystemMode(), "zipcodes"); err != nil {
		t.Fatalf("SecureStartupPaths rejected an external YAML symlink: %v", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("external symlink target mode = %04o, want unchanged 0644", got)
	}
}

func TestSecureStartupPathsSecuresInternalDropInSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dropInDir, "source.yml")
	if err := os.WriteFile(target, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source.yml", filepath.Join(dropInDir, "linked.yml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, filepath.Join(root, "data"), IsSystemMode(), "zipcodes"); err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(dropInDir, "source.yml")
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("nested symlink target mode = %04o, want 0600", got)
	}
}

func TestSecureStartupPathsFollowsSymlinkedRoots(t *testing.T) {
	for _, rootName := range []string{"config", "data"} {
		t.Run(rootName, func(t *testing.T) {
			root := t.TempDir()
			configDir := filepath.Join(root, "config")
			dataDir := filepath.Join(root, "data")
			if err := os.MkdirAll(configDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(root, "outside")
			if err := os.Mkdir(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(root, rootName+"-link")
			if err := os.Symlink(outside, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if rootName == "config" {
				configDir = link
			} else {
				dataDir = link
			}
			if err := SecureStartupPaths(configDir, dataDir, IsSystemMode(), "zipcodes"); err != nil {
				t.Fatalf("SecureStartupPaths rejected symlinked %s root: %v", rootName, err)
			}
		})
	}
}

func TestContainerBaseDirectoryIsAccessibleAfterServiceDrop(t *testing.T) {
	for _, test := range []struct {
		path string
		want string
	}{
		{path: "/config/zipcodes", want: "/config"},
		{path: "/config/custom/zipcodes", want: "/config"},
		{path: "/data/zipcodes", want: "/data"},
		{path: "/configuration/zipcodes", want: ""},
		{path: "/config", want: ""},
	} {
		if got := containerBaseDirectory(test.path); got != test.want {
			t.Errorf("containerBaseDirectory(%q) = %q, want %q", test.path, got, test.want)
		}
	}

	base := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureContainerBaseDirectory(base); err != nil {
		t.Fatalf("ensureContainerBaseDirectory() error = %v", err)
	}
	info, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("container base directory mode = %04o, want 0755", got)
	}
}

func TestSecureContainerStartupParentsOnlyRepairsSystemContainers(t *testing.T) {
	if err := secureContainerStartupParents("/config/zipcodes", "/data/zipcodes", false, true); err != nil {
		t.Fatalf("non-system container parent check failed: %v", err)
	}
	if err := secureContainerStartupParents("/config/zipcodes", "/data/zipcodes", true, false); err != nil {
		t.Fatalf("non-container parent check failed: %v", err)
	}
}
