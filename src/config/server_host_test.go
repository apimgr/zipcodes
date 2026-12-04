package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadFileRetainsDedicatedServerHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  fqdn: reference.example.test\n  host: certificate.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "certificate.example.test" || cfg.Server.FQDN != "reference.example.test" {
		t.Fatalf("loaded host/fqdn = %q/%q", cfg.Server.Host, cfg.Server.FQDN)
	}
}
