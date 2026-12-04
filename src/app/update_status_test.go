package app

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestPrintPersistedUpdateStatusShowsLastSuccessAndScheduledFailure(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Server.Database.URL = filepath.Join(dataDir, "server.db")
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	checkedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	state := database.UpdateCheckState{
		Channel: "stable", CurrentVersion: RuntimeVersion, LatestVersion: "v9.9.9",
		Available: true, CheckedAt: checkedAt,
	}
	if err := db.SaveUpdateCheckState(state); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveScheduledTaskWithSchedule("update_check", "@every 1h", checkedAt.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordScheduledTaskRun("update_check", checkedAt.Add(time.Minute), checkedAt.Add(2*time.Minute), errors.New("network unavailable")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	output := captureStdout(t, func() { printPersistedUpdateStatus(cfg, dataDir, "en") })
	for _, want := range []string{
		"Update: available", "Latest version: v9.9.9", "Displayed result is the last successful update check.",
		"Latest scheduled update check: failed",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("status output %q does not contain %q", output, want)
		}
	}
	if strings.Contains(output, "network unavailable") {
		t.Fatalf("status exposed internal scheduler error: %q", output)
	}
}

func TestPrintPersistedUpdateStatusMarksStaleAndWrongVersionUnknown(t *testing.T) {
	for _, test := range []struct {
		name          string
		current       string
		checkedAt     time.Time
		wantLastCheck bool
	}{
		{name: "stale", current: RuntimeVersion, checkedAt: time.Now().UTC().Add(-49 * time.Hour), wantLastCheck: true},
		{name: "different binary", current: "old-version", checkedAt: time.Now().UTC().Add(-time.Hour), wantLastCheck: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir := t.TempDir()
			cfg := config.DefaultConfig()
			cfg.Server.Database.URL = filepath.Join(dataDir, "server.db")
			db, _, err := openMaintenanceDatabase(cfg, dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SaveUpdateCheckState(database.UpdateCheckState{
				Channel: "stable", CurrentVersion: test.current, LatestVersion: "v9.9.9",
				Available: true, CheckedAt: test.checkedAt,
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			output := captureStdout(t, func() { printPersistedUpdateStatus(cfg, dataDir, "en") })
			if !strings.Contains(output, "Update: unknown") {
				t.Fatalf("status output = %q, want unknown update state", output)
			}
			if test.wantLastCheck && !strings.Contains(output, "Last successful update check:") {
				t.Fatalf("status output = %q, want last successful check time", output)
			}
		})
	}
}

func TestFailedManualUpdateCheckPreservesLastSuccessfulResult(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Server.Database.URL = filepath.Join(dataDir, "server.db")
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	want := database.UpdateCheckState{
		Channel: "stable", CurrentVersion: RuntimeVersion, LatestVersion: "v9.9.9",
		Available: true, CheckedAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
	}
	if err := db.SaveUpdateCheckState(want); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	checkErr := errors.New("release service unavailable")
	if err := persistManualUpdateCheck(cfg, dataDir, nil, checkErr); !errors.Is(err, checkErr) {
		t.Fatalf("failed manual check error = %v, want %v", err, checkErr)
	}
	db, _, err = openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	got, exists, err := db.GetUpdateCheckState()
	if err != nil || !exists {
		t.Fatalf("GetUpdateCheckState() = exists %t, err %v", exists, err)
	}
	if got != want {
		t.Fatalf("failed manual check replaced last success: got %#v, want %#v", got, want)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}
