//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetStartAtLogin(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	entryPath := filepath.Join(configRoot, "autostart", "zipcodes-cli.desktop")
	if enabled, err := startAtLoginEnabled(); err != nil || enabled {
		t.Fatalf("initial login startup state = %t, %v; want disabled", enabled, err)
	}
	if err := setStartAtLogin(true); err != nil {
		t.Fatalf("enable login startup: %v", err)
	}
	if enabled, err := startAtLoginEnabled(); err != nil || !enabled {
		t.Fatalf("enabled login startup state = %t, %v; want enabled", enabled, err)
	}
	entry, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("read login startup entry: %v", err)
	}
	if !strings.Contains(string(entry), "Exec=\"") || !strings.Contains(string(entry), "Terminal=false") {
		t.Fatalf("login startup entry is incomplete: %q", entry)
	}
	info, err := os.Stat(entryPath)
	if err != nil {
		t.Fatalf("stat login startup entry: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("login startup entry permissions = %o, want 600", info.Mode().Perm())
	}
	if err := setStartAtLogin(false); err != nil {
		t.Fatalf("disable login startup: %v", err)
	}
	if _, err := os.Stat(entryPath); !os.IsNotExist(err) {
		t.Fatalf("login startup entry still exists after disabling: %v", err)
	}
	if enabled, err := startAtLoginEnabled(); err != nil || enabled {
		t.Fatalf("disabled login startup state = %t, %v; want disabled", enabled, err)
	}
}

func TestEscapeDesktopExec(t *testing.T) {
	got := escapeDesktopExec(`/home/user/ZIP Codes/100%/cli\test`)
	want := `/home/user/ZIP Codes/100%%/cli\\test`
	if got != want {
		t.Fatalf("escapeDesktopExec() = %q, want %q", got, want)
	}
}

func TestStartAtLoginEnabledRejectsSymlink(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	entryPath := filepath.Join(configRoot, "autostart", "zipcodes-cli.desktop")
	if err := os.MkdirAll(filepath.Dir(entryPath), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(configRoot, "startup-target")
	if err := os.WriteFile(target, []byte("[Desktop Entry]\nExec=zipcodes-cli\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, entryPath); err != nil {
		t.Fatal(err)
	}
	if enabled, err := startAtLoginEnabled(); err == nil || enabled {
		t.Fatalf("symlink login startup state = %t, %v; want error and disabled", enabled, err)
	}
}
