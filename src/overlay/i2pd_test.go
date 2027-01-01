package overlay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestI2PDAtomicPrivateConfigWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i2pd", "i2pd.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("[sam]\nenabled = true\n")
	if err := atomicPrivateWrite(path, contents); err != nil {
		t.Fatalf("write i2pd config: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(contents) {
		t.Fatalf("i2pd config = %q, %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("i2pd config mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := atomicPrivateWrite(path, []byte("replacement\n")); err != nil {
		t.Fatalf("replace i2pd config: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil || string(got) != "replacement\n" {
		t.Fatalf("replaced i2pd config = %q, %v", got, err)
	}
}

func TestUnusedI2PProviderPort(t *testing.T) {
	port, err := unusedPort()
	if err != nil {
		t.Fatal(err)
	}
	if port < 64000 || port > 64999 {
		t.Fatalf("unused provider port = %d, outside reserved range", port)
	}
}

func TestFirstExistingI2PCertificateDirectoryUsesRequiredOrder(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	if err := os.Mkdir(first, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(second, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := firstExistingI2PCertificateDirectory([]string{first, second})
	if err != nil || got != first {
		t.Fatalf("first existing cert directory = %q, %v; want %q", got, err, first)
	}
}

func TestFirstExistingI2PCertificateDirectoryReportsUnavailable(t *testing.T) {
	candidates := []string{filepath.Join(t.TempDir(), "missing-one"), filepath.Join(t.TempDir(), "missing-two")}
	got, err := firstExistingI2PCertificateDirectory(candidates)
	if got != "" || !errors.Is(err, ErrI2PReseedCertificatesUnavailable) {
		t.Fatalf("missing cert directories = %q, %v; want typed unavailable error", got, err)
	}
	for _, candidate := range candidates {
		if !strings.Contains(err.Error(), candidate) {
			t.Errorf("unavailable error %q omits checked path %q", err, candidate)
		}
	}
}
