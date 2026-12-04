//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareSystemPIDDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "run", "apimgr", "zipcodes")
	if err := prepareSystemPIDDirectory(directory, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("prepareSystemPIDDirectory() error = %v", err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		t.Fatalf("stat PID directory: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o755 {
		t.Fatalf("PID directory mode = %v, want directory 0755", info.Mode())
	}
}
