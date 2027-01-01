package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnknownKeysAreRemovedWithExactBackupAndCommentsPreserved(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := []byte("# base file comment\nserver:\n  port: 8080\n  unknown_setting: true # keep this comment\n# retained section comment\nweb:\n  title: Zipcodes\nunknown_section:\n  value: discarded\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	warnUnknownConfigFile(path, ServerConfig{})

	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), "unknown_setting") || strings.Contains(string(cleaned), "unknown_section") {
		t.Fatalf("unknown keys remain after cleanup:\n%s", cleaned)
	}
	for _, comment := range []string{"# base file comment", "# keep this comment", "# retained section comment"} {
		if !strings.Contains(string(cleaned), comment) {
			t.Errorf("comment %q was lost during cleanup:\n%s", comment, cleaned)
		}
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backup, original) {
		t.Fatal("backup is not a byte-for-byte copy of the original file")
	}
	info, err := os.Stat(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %04o, want 0600", info.Mode().Perm())
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("rewritten config mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestRetiredDataSettingsAreRemovedWithoutMigration(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := []byte("data:\n  security_dir: /old/security\n  cve:\n    source: https://old.example/nvd\n  nvd:\n    url: https://nvd.nist.gov/feeds/json/cve/2.0\n  trivy:\n    enabled: false\n    source: ghcr.io/old/trivy\n    url: ghcr.io/aquasecurity/trivy-db:2\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	warnUnknownConfigFile(path, DefaultConfig())

	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cleaned, []byte("security_dir:")) || bytes.Contains(cleaned, []byte("cve:")) || bytes.Contains(cleaned, []byte("old.example")) || bytes.Contains(cleaned, []byte("ghcr.io/old/trivy")) || bytes.Contains(cleaned, []byte("source:")) || !bytes.Contains(cleaned, []byte("https://nvd.nist.gov/feeds/json/cve/2.0")) || !bytes.Contains(cleaned, []byte("ghcr.io/aquasecurity/trivy-db:2")) {
		t.Fatalf("retired data settings were migrated or current NVD URL was lost:\n%s", cleaned)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil || !bytes.Equal(backup, original) {
		t.Fatalf("retired data settings backup = %q, error %v", backup, err)
	}
}

func TestUnknownKeyCleanupLeavesMalformedFileAndSymlinkAlone(t *testing.T) {
	directory := t.TempDir()
	malformed := filepath.Join(directory, "malformed.yml")
	malformedBytes := []byte("server: [unterminated\n")
	if err := os.WriteFile(malformed, malformedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	warnUnknownConfigFile(malformed, ServerConfig{})
	got, err := os.ReadFile(malformed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, malformedBytes) {
		t.Fatal("malformed file was changed")
	}
	if _, err := os.Stat(malformed + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("malformed backup stat error = %v, want not-exist", err)
	}

	target := filepath.Join(directory, "target.yml")
	targetBytes := []byte("server:\n  unknown_setting: true\n")
	if err := os.WriteFile(target, targetBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "linked.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	warnUnknownConfigFile(link, ServerConfig{})
	got, err = os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, targetBytes) {
		t.Fatal("symlink target was changed during read-only drop-in cleanup")
	}
	if _, err := os.Stat(link + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("symlink backup stat error = %v, want not-exist", err)
	}
}

func TestUnknownKeyCleanupDoesNotCreateMissingDropIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.d", "10-custom.yml")
	warnUnknownConfigFile(path, ServerConfig{})
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("cleanup created server.d: %v", err)
	}
}
