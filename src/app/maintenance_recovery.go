package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type maintenanceRecoveryMarker struct {
	Since string `json:"since"`
}

func maintenanceRecoveryMarkerPath(dataDir string) string {
	return filepath.Join(dataDir, ".maintenance-exhausted.json")
}

func readMaintenanceRecoveryMarker(dataDir string) (*maintenanceRecoveryMarker, error) {
	path := maintenanceRecoveryMarkerPath(dataDir)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect maintenance recovery marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("maintenance recovery marker is not a private regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read maintenance recovery marker: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	var marker maintenanceRecoveryMarker
	if err := decoder.Decode(&marker); err != nil {
		return nil, fmt.Errorf("decode maintenance recovery marker: %w", err)
	}
	if _, err := time.Parse(time.RFC3339, marker.Since); err != nil || strings.TrimSpace(marker.Since) == "" {
		return nil, errors.New("maintenance recovery marker has an invalid start time")
	}
	return &marker, nil
}

func writeMaintenanceRecoveryMarker(dataDir string, since time.Time) error {
	if dataDir == "" || since.IsZero() {
		return errors.New("maintenance recovery marker requires a data directory and start time")
	}
	contents, err := json.Marshal(maintenanceRecoveryMarker{Since: since.UTC().Format(time.RFC3339)})
	if err != nil {
		return fmt.Errorf("encode maintenance recovery marker: %w", err)
	}
	file, err := os.CreateTemp(dataDir, ".maintenance-marker-*.tmp")
	if err != nil {
		return fmt.Errorf("create maintenance recovery marker: %w", err)
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("secure maintenance recovery marker: %w", err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return fmt.Errorf("write maintenance recovery marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync maintenance recovery marker: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close maintenance recovery marker: %w", err)
	}
	path := maintenanceRecoveryMarkerPath(dataDir)
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("publish maintenance recovery marker: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("secure published maintenance recovery marker: %w", err)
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

func removeMaintenanceRecoveryMarker(dataDir string) error {
	path := maintenanceRecoveryMarkerPath(dataDir)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove maintenance recovery marker: %w", err)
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
