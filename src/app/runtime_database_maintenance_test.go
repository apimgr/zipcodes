package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/server"
)

func TestRuntimeDatabaseRecoveryClearsMaintenanceAfterWriteProbe(t *testing.T) {
	dataDir := t.TempDir()
	auditDir := t.TempDir()
	manager, err := logging.Configure(auditDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	db, err := database.Initialize(filepath.Join(t.TempDir(), "runtime-recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	application := server.New(db, cfg, "127.0.0.1", "8080", "1.0.0", "", "", nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	recovery := &runtimeDatabaseRecovery{ctx: ctx, cfg: cfg, db: db, server: application, dataDir: dataDir, interval: 100 * time.Millisecond, maxAttempts: 2}
	recovery.enter(errors.New("disk I/O error"))

	maintenanceResponse := httptest.NewRecorder()
	application.Router().ServeHTTP(maintenanceResponse, httptest.NewRequest(http.MethodPost, "/api/v1/runtime-maintenance-probe", nil))
	if maintenanceResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("write during runtime maintenance status = %d, want 503", maintenanceResponse.Code)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		recovery.mu.Lock()
		active := recovery.active
		recovery.mu.Unlock()
		if !active {
			break
		}
		time.Sleep(time.Millisecond)
	}
	recovery.mu.Lock()
	active := recovery.active
	recovery.mu.Unlock()
	if active {
		t.Fatal("runtime maintenance did not clear after a successful write probe")
	}
	if marker, err := readMaintenanceRecoveryMarker(dataDir); err != nil || marker != nil {
		t.Fatalf("runtime maintenance state after recovery = %#v, %v", marker, err)
	}

	resumedResponse := httptest.NewRecorder()
	application.Router().ServeHTTP(resumedResponse, httptest.NewRequest(http.MethodPost, "/api/v1/runtime-maintenance-probe", nil))
	if resumedResponse.Code != http.StatusNotFound {
		t.Fatalf("write after recovery status = %d, want route-level 404", resumedResponse.Code)
	}
}
