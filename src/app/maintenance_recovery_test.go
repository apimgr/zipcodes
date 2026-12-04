package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintenanceRecoveryMarkerRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	since := time.Date(2026, time.December, 2, 15, 4, 5, 0, time.FixedZone("offset", 2*60*60))
	if err := writeMaintenanceRecoveryMarker(dataDir, since); err != nil {
		t.Fatal(err)
	}
	path := maintenanceRecoveryMarkerPath(dataDir)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode = %04o, want 0600", info.Mode().Perm())
	}
	marker, err := readMaintenanceRecoveryMarker(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if marker == nil || marker.Since != "2026-12-02T13:04:05Z" {
		t.Fatalf("maintenance recovery marker = %#v", marker)
	}
	if err := removeMaintenanceRecoveryMarker(dataDir); err != nil {
		t.Fatal(err)
	}
	marker, err = readMaintenanceRecoveryMarker(dataDir)
	if err != nil || marker != nil {
		t.Fatalf("marker after removal = %#v, %v", marker, err)
	}
}

func TestReadMaintenanceRecoveryMarkerRejectsSymlink(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(dataDir, "target")
	if err := os.WriteFile(target, []byte(`{"since":"2026-12-02T13:04:05Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, maintenanceRecoveryMarkerPath(dataDir)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := readMaintenanceRecoveryMarker(dataDir); err == nil {
		t.Fatal("symlinked recovery marker was accepted")
	}
}

func TestMaintenanceRecoveredValuesIncludeCauseTimeAndStatus(t *testing.T) {
	recoveredAt := time.Date(2026, time.December, 2, 15, 4, 5, 0, time.FixedZone("offset", -5*60*60))
	values := maintenanceRecoveredValues(map[string]string{"duration": "2m", "reason": "database_connection"}, "operator_restart", recoveredAt)
	if values["recovery_cause"] != "operator_restart" || values["reason"] != "database_connection" || values["status"] != "normal" || values["recovered_at"] != "2026-12-02T20:04:05Z" || values["duration"] != "2m" {
		t.Fatalf("recovery notification values = %#v", values)
	}
	values = maintenanceRecoveredValues(map[string]string{"reason": "database_connection"}, "self_healing", recoveredAt)
	if values["recovery_cause"] != "self_healing" || values["reason"] != "database_connection" || values["status"] != "normal" {
		t.Fatalf("self-healing notification values = %#v", values)
	}
}
