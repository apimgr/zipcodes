//go:build !windows

package app

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVerifyAuditAppendTargetRejectsFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyAuditAppendTarget(path); err == nil {
		t.Fatal("FIFO audit log was accepted")
	}
}
