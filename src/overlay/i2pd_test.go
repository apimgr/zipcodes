package overlay

import (
	"os"
	"path/filepath"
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
