package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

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
		{name: "owner read only", mode: 0o444, wantWarn: true},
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
			err := securePrivateFileWith(path, func(string) error {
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

func TestUnsecurableDropInIsIgnoredAndLogged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsafe.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnings := 0
	err := secureDropInFileWith(path, func(string) error {
		return errors.New("permission denied")
	}, func(got string) {
		if got != path {
			t.Errorf("warning path = %s, want %s", got, path)
		}
		warnings++
	})
	if err != nil {
		t.Fatalf("unsecurable drop-in stopped startup: %v", err)
	}
	if warnings != 1 {
		t.Fatalf("warnings = %d, want 1", warnings)
	}
}

func TestSecureStartupPathsEnforcesPrivateModesBeforeUse(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	legacyDropInDir := filepath.Join(configDir, "yaml.d")
	if err := os.MkdirAll(legacyDropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(legacyDropInDir, "local.yml")} {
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
	dropInDir := filepath.Join(configDir, "server.d")
	if _, err := os.Stat(legacyDropInDir); !os.IsNotExist(err) {
		t.Fatalf("legacy yaml.d was not renamed: %v", err)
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

func TestSecureStartupPathsCoversEveryPrivateTree(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	directories := []string{
		filepath.Join(configDir, "assets"), filepath.Join(configDir, "security"), filepath.Join(configDir, "ssl"),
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

func TestSecureStartupPathsIgnoresExternalYAMLSymlinks(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	yamlDir := filepath.Join(configDir, "yaml.d")
	if err := os.MkdirAll(yamlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside.yml")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(yamlDir, "linked.yml")); err != nil {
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

func TestSecureStartupPathsSecuresInternalYAMLSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	yamlDir := filepath.Join(configDir, "yaml.d")
	if err := os.MkdirAll(yamlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(yamlDir, "source.yml")
	if err := os.WriteFile(target, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source.yml", filepath.Join(yamlDir, "linked.yml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := SecureStartupPaths(configDir, filepath.Join(root, "data"), IsSystemMode(), "zipcodes"); err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(configDir, "server.d", "source.yml")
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
