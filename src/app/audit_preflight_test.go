package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyAuditAppendTargetRequiresExistingRegularFile(t *testing.T) {
	directory := t.TempDir()
	logPath := filepath.Join(directory, "audit.log")
	if err := verifyAuditAppendTarget(logPath); err == nil {
		t.Fatal("missing audit log was accepted")
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("preflight created missing audit log: %v", err)
	}
	if err := os.WriteFile(logPath, []byte("existing audit entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyAuditAppendTarget(logPath); err != nil {
		t.Fatalf("existing regular audit log was rejected: %v", err)
	}
	contents, err := os.ReadFile(logPath)
	if err != nil || string(contents) != "existing audit entry\n" {
		t.Fatalf("preflight changed audit log: contents=%q err=%v", contents, err)
	}
}

func TestVerifyAuditAppendTargetRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target.log")
	link := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	if err := verifyAuditAppendTarget(link); err == nil {
		t.Fatal("symlink audit log was accepted")
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != "keep\n" {
		t.Fatalf("symlink target changed: contents=%q err=%v", contents, err)
	}
}
