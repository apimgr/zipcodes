package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFileIgnoresUndeclaredServerHostnameSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  fqdn: reference.example.test\n  host: certificate.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.FQDN != resolveConfigFQDN() {
		t.Fatalf("runtime FQDN = %q, want static resolver result %q", cfg.Server.FQDN, resolveConfigFQDN())
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "fqdn:") || strings.Contains(string(data), "host:") {
		t.Fatalf("undeclared server hostname settings were not removed: %q, %v", data, err)
	}
}
