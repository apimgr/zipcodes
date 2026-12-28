package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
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
	if marker == nil || marker.Since != "2026-12-02T13:04:05Z" || marker.Reason != "database_connection" || marker.Phase != "open" || !validMaintenanceEpisodeID(marker.EpisodeID) {
		t.Fatalf("maintenance recovery marker = %#v", marker)
	}
	if err := updateMaintenanceRecoveryPhase(dataDir, marker, "notification_suppressed"); err != nil {
		t.Fatal(err)
	}
	marker, err = readMaintenanceRecoveryMarker(dataDir)
	if err != nil || marker == nil || marker.Phase != "notification_suppressed" {
		t.Fatalf("terminal maintenance recovery marker = %#v, %v", marker, err)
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
	if err := os.WriteFile(target, []byte(`{"episode_id":"0192a680-0000-7000-8000-000000000000","reason":"database_connection","since":"2026-12-02T13:04:05Z","phase":"open"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, maintenanceRecoveryMarkerPath(dataDir)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := readMaintenanceRecoveryMarker(dataDir); err == nil {
		t.Fatal("symlinked recovery marker was accepted")
	}
}

func TestCompleteMaintenanceRecoveryAppendsOnceAndPersistsNotificationDecision(t *testing.T) {
	dataDir := t.TempDir()
	auditDir := t.TempDir()
	manager, err := logging.Configure(auditDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close audit manager: %v", err)
		}
	}()
	since := time.Date(2026, time.December, 2, 13, 4, 5, 0, time.UTC)
	if err := writeMaintenanceRecoveryMarker(dataDir, since); err != nil {
		t.Fatal(err)
	}
	marker, err := readMaintenanceRecoveryMarker(dataDir)
	if err != nil || marker == nil {
		t.Fatalf("read open episode: %#v, %v", marker, err)
	}
	if _, err := logging.AuditRequiredWithID(logging.AuditEvent{
		Event: "server.maintenance_exited", Category: "server", ActorType: "system", Source: "system", Success: true,
		Details: map[string]any{"episode_id": marker.EpisodeID, "operation_id": marker.EpisodeID, "reason": marker.Reason, "recovery_cause": "self_healing"},
	}); err != nil {
		t.Fatal(err)
	}
	notifications := 0
	send := func(values map[string]string) {
		notifications++
		if values["recovery_cause"] != "self_healing" || values["status"] != "normal" {
			t.Errorf("recovery notification values = %#v", values)
		}
	}
	recoveredAt := since.Add(90 * time.Second)
	if err := completeMaintenanceRecovery(dataDir, marker, "self_healing", recoveredAt, func() bool {
		contents, err := os.ReadFile(filepath.Join(auditDir, "audit.log"))
		return err == nil && strings.Contains(string(contents), "server.maintenance_exited")
	}, send); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("recovery notification calls = %d, want 1", notifications)
	}
	if err := completeMaintenanceRecovery(dataDir, marker, "self_healing", recoveredAt, func() bool { return true }, send); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("retry repeated recovery notification, calls = %d", notifications)
	}
	contents, err := os.ReadFile(filepath.Join(auditDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var event struct {
		Event   string         `json:"event"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(contents), &event); err != nil {
		t.Fatal(err)
	}
	if event.Event != "server.maintenance_exited" || event.Details["episode_id"] != marker.EpisodeID || event.Details["operation_id"] != marker.EpisodeID || event.Details["recovery_cause"] != "self_healing" {
		t.Fatalf("maintenance recovery audit event = %#v", event)
	}
	if value, readErr := readMaintenanceRecoveryMarker(dataDir); readErr != nil || value != nil {
		t.Fatalf("state after completed recovery = %#v, %v", value, readErr)
	}
	if strings.Count(string(contents), "server.maintenance_exited") != 1 {
		t.Fatalf("maintenance exit audit count = %d", strings.Count(string(contents), "server.maintenance_exited"))
	}
}

func TestCompletedMaintenanceRecoveryRestartDoesNotNotifyAgain(t *testing.T) {
	dataDir := t.TempDir()
	if err := writeMaintenanceRecoveryMarker(dataDir, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	marker, err := readMaintenanceRecoveryMarker(dataDir)
	if err != nil || marker == nil {
		t.Fatalf("read open episode: %#v, %v", marker, err)
	}
	if err := updateMaintenanceRecoveryPhase(dataDir, marker, "notification_attempted"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := completeMaintenanceRecovery(dataDir, marker, "operator_restart", time.Now().UTC(), func() bool { return true }, func(map[string]string) { calls++ }); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("restart repeated notification %d times", calls)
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
