package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIUpdateCompletionUsesPrivateMarker(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("ZIPCODES_UPDATE_OLD_VERSION", "ignored-environment-value")

	if err := writeCLIUpdateCompletionMarker("previous-version"); err != nil {
		t.Fatal(err)
	}
	markerPath, err := cliUpdateCompletionMarkerPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode = %04o, want 0600", info.Mode().Perm())
	}
	if got, err := os.Stat(filepath.Dir(markerPath)); err != nil || got.Mode().Perm() != 0o700 {
		t.Fatalf("marker directory mode/stat = %v, %v; want mode 0700", got, err)
	}

	var output bytes.Buffer
	if err := recordPendingUpdateEventWithAudit(&output, func(string, map[string]string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	line := output.String()
	if !strings.Contains(line, "event=cli.update_completed") || !strings.Contains(line, "old_version=previous-version") {
		t.Fatalf("completion event = %q", line)
	}
	if strings.Contains(line, "ignored-environment-value") {
		t.Fatalf("event used an environment value: %q", line)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker remains after event: %v", err)
	}
}

func TestCLIUpdateCompletionKeepsMarkerWhenAuditWriteFails(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if err := writeCLIUpdateCompletionMarker("previous-version"); err != nil {
		t.Fatal(err)
	}
	markerPath, err := cliUpdateCompletionMarkerPath()
	if err != nil {
		t.Fatal(err)
	}
	err = recordPendingUpdateEventWithAudit(&bytes.Buffer{}, func(string, map[string]string) error { return os.ErrPermission })
	if err == nil {
		t.Fatal("recording completion event succeeded with an invalid audit directory")
	}
	if _, statErr := os.Stat(markerPath); statErr != nil {
		t.Fatalf("pending marker was not preserved after failure: %v", statErr)
	}
}
