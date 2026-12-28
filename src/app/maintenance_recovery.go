package app

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
)

type maintenanceRecoveryMarker struct {
	EpisodeID string `json:"episode_id"`
	Reason    string `json:"reason"`
	Since     string `json:"since"`
	Phase     string `json:"phase"`
}

func maintenanceRecoveryMarkerPath(dataDir string) string {
	return filepath.Join(dataDir, "maintenance-state.json")
}

func readMaintenanceRecoveryMarker(dataDir string) (*maintenanceRecoveryMarker, error) {
	path := maintenanceRecoveryMarkerPath(dataDir)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect maintenance recovery state: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, errors.New("maintenance recovery state is not a mode-0600 regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read maintenance recovery state: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	var marker maintenanceRecoveryMarker
	if err := decoder.Decode(&marker); err != nil {
		return nil, fmt.Errorf("decode maintenance recovery state: %w", err)
	}
	if !validMaintenanceEpisodeID(marker.EpisodeID) || marker.Reason != "database_connection" {
		return nil, errors.New("maintenance recovery state has invalid episode identity or reason")
	}
	if _, err := time.Parse(time.RFC3339, marker.Since); err != nil || strings.TrimSpace(marker.Since) == "" {
		return nil, errors.New("maintenance recovery state has an invalid start time")
	}
	if marker.Phase != "open" && marker.Phase != "notification_suppressed" && marker.Phase != "notification_attempted" {
		return nil, errors.New("maintenance recovery state has an invalid phase")
	}
	return &marker, nil
}

func writeMaintenanceRecoveryMarker(dataDir string, since time.Time) error {
	if dataDir == "" || since.IsZero() {
		return errors.New("maintenance recovery state requires a data directory and start time")
	}
	episodeID, err := newMaintenanceEpisodeID(since)
	if err != nil {
		return fmt.Errorf("create maintenance episode id: %w", err)
	}
	marker := maintenanceRecoveryMarker{
		EpisodeID: episodeID,
		Reason:    "database_connection",
		Since:     since.UTC().Format(time.RFC3339),
		Phase:     "open",
	}
	return writeMaintenanceRecoveryState(dataDir, marker)
}

func newMaintenanceEpisodeID(now time.Time) (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[6:]); err != nil {
		return "", err
	}
	millis := uint64(now.UnixMilli())
	for index := 5; index >= 0; index-- {
		value[index] = byte(millis)
		millis >>= 8
	}
	value[6] = value[6]&0x0f | 0x70
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func validMaintenanceEpisodeID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || value[14] != '7' {
		return false
	}
	for index, character := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return strings.ContainsRune("89ab", rune(value[19]))
}

func updateMaintenanceRecoveryPhase(dataDir string, marker *maintenanceRecoveryMarker, phase string) error {
	if marker == nil || marker.Phase != "open" || (phase != "notification_suppressed" && phase != "notification_attempted") {
		return errors.New("invalid maintenance recovery phase transition")
	}
	updated := *marker
	updated.Phase = phase
	if err := writeMaintenanceRecoveryState(dataDir, updated); err != nil {
		return err
	}
	*marker = updated
	return nil
}

func ensureMaintenanceRecoveryEpisode(dataDir string, marker **maintenanceRecoveryMarker, since time.Time) error {
	if marker == nil {
		return errors.New("maintenance recovery state destination is missing")
	}
	if *marker == nil {
		loaded, err := readMaintenanceRecoveryMarker(dataDir)
		if err != nil {
			return err
		}
		if loaded == nil {
			if err := writeMaintenanceRecoveryMarker(dataDir, since); err != nil {
				return err
			}
			loaded, err = readMaintenanceRecoveryMarker(dataDir)
			if err != nil {
				return err
			}
		}
		*marker = loaded
	}
	if *marker == nil {
		return errors.New("maintenance recovery state was not published")
	}
	if (*marker).Phase != "open" {
		return errors.New("maintenance recovery episode is already terminal")
	}
	_, err := logging.AuditRequiredWithID(logging.AuditEvent{
		Event: "server.maintenance_entered", Category: "server", Severity: "error", ActorType: "system",
		Details: map[string]any{
			"episode_id":   (*marker).EpisodeID,
			"operation_id": (*marker).EpisodeID + ":entered",
			"reason":       (*marker).Reason,
		}, Source: "system", Success: false,
	})
	if err != nil {
		return fmt.Errorf("append maintenance entry audit event: %w", err)
	}
	return nil
}

func writeMaintenanceRecoveryState(dataDir string, marker maintenanceRecoveryMarker) error {
	contents, err := json.Marshal(marker)
	if err != nil {
		return fmt.Errorf("encode maintenance recovery state: %w", err)
	}
	file, err := os.CreateTemp(dataDir, ".maintenance-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create maintenance recovery state: %w", err)
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("secure maintenance recovery state: %w", err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return fmt.Errorf("write maintenance recovery state: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync maintenance recovery state: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close maintenance recovery state: %w", err)
	}
	path := maintenanceRecoveryMarkerPath(dataDir)
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("publish maintenance recovery state: %w", err)
	}
	directory, err := os.Open(dataDir)
	if err != nil {
		return fmt.Errorf("open maintenance recovery directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync maintenance recovery directory: %w", err)
	}
	return nil
}

func completeMaintenanceRecovery(dataDir string, marker *maintenanceRecoveryMarker, cause string, recoveredAt time.Time, notificationReady func() bool, send func(map[string]string)) error {
	if marker == nil {
		return errors.New("maintenance recovery state is missing")
	}
	if marker.Phase != "open" {
		return removeMaintenanceRecoveryMarker(dataDir)
	}
	startedAt, err := time.Parse(time.RFC3339, marker.Since)
	if err != nil {
		return fmt.Errorf("parse maintenance recovery start: %w", err)
	}
	duration := recoveredAt.Sub(startedAt)
	if duration < 0 {
		duration = 0
	}
	details := map[string]any{
		"episode_id":       marker.EpisodeID,
		"operation_id":     marker.EpisodeID,
		"reason":           marker.Reason,
		"recovery_cause":   cause,
		"duration_seconds": int64(duration.Seconds()),
	}
	if _, err := logging.AuditRequiredWithID(logging.AuditEvent{
		Event: "server.maintenance_exited", Category: "server", ActorType: "system",
		Details: details, Source: "system", Success: true,
	}); err != nil {
		return fmt.Errorf("append maintenance recovery audit event: %w", err)
	}
	phase := "notification_suppressed"
	if notificationReady != nil && notificationReady() && send != nil {
		phase = "notification_attempted"
	}
	if err := updateMaintenanceRecoveryPhase(dataDir, marker, phase); err != nil {
		return err
	}
	if phase == "notification_attempted" {
		send(map[string]string{
			"reason": marker.Reason, "duration": duration.Round(time.Second).String(),
			"duration_seconds": fmt.Sprint(int64(duration.Seconds())),
			"recovery_cause":   cause, "recovered_at": recoveredAt.UTC().Format(time.RFC3339), "status": "normal",
		})
	}
	return removeMaintenanceRecoveryMarker(dataDir)
}

func removeMaintenanceRecoveryMarker(dataDir string) error {
	path := maintenanceRecoveryMarkerPath(dataDir)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove maintenance recovery state: %w", err)
	}
	directory, err := os.Open(dataDir)
	if err != nil {
		return fmt.Errorf("open maintenance recovery directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync maintenance recovery directory: %w", err)
	}
	return nil
}

func maintenanceRecoveredValues(values map[string]string, cause string, recoveredAt time.Time) map[string]string {
	result := make(map[string]string, len(values)+3)
	for key, value := range values {
		result[key] = value
	}
	result["recovery_cause"] = cause
	result["recovered_at"] = recoveredAt.UTC().Format(time.RFC3339)
	result["status"] = "normal"
	return result
}
