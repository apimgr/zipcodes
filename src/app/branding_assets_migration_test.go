package app

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateBrandingAssetsCopiesVerifiesAndRemovesLegacyDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	legacyDir := filepath.Join(configDir, "assets")
	assetsDir := filepath.Join(dataDir, "assets")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("legacy brand image")
	if err := os.WriteFile(filepath.Join(legacyDir, "logo.svg"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := migrateBrandingAssets(configDir, assetsDir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(assetsDir, "logo.svg"))
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("migrated content = %q, %v", got, err)
	}
	info, err := os.Stat(filepath.Join(assetsDir, "logo.svg"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("migrated mode = %v, %v; want 0600", info, err)
	}
	if _, err := os.Lstat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy directory remains after migration: %v", err)
	}
}

func TestMigrateBrandingAssetsKeepsLegacyCopyOnNameConflict(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	legacyDir := filepath.Join(configDir, "assets")
	assetsDir := filepath.Join(dataDir, "assets")
	for _, directory := range []string{legacyDir, assetsDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	legacy := []byte("legacy image")
	current := []byte("current image")
	if err := os.WriteFile(filepath.Join(legacyDir, "logo.svg"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.svg"), current, 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	if err := migrateBrandingAssets(configDir, assetsDir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "WARN legacy branding assets remain at "+legacyDir) {
		t.Fatalf("conflict warning = %q", output.String())
	}
	for path, want := range map[string][]byte{
		filepath.Join(legacyDir, "logo.svg"): legacy,
		filepath.Join(assetsDir, "logo.svg"): current,
	} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
}
