package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRuntimeDatabaseMaintenanceRejectsWritesAndKeepsReadsAvailable(t *testing.T) {
	application := &Server{}
	nextCalls := 0
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { nextCalls++ })
	now := time.Now().UTC()
	nextAttempt := now.Add(30 * time.Second)
	application.SetRuntimeDatabaseMaintenance(RuntimeDatabaseMaintenance{
		Active: true, Since: now, Attempts: 2, MaxAttempts: 3, NextAttempt: &nextAttempt,
	})
	handler := application.databaseSyncMiddleware(next)

	write := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader("{}"))
	request.Header.Set("Accept", "application/json")
	handler.ServeHTTP(write, request)
	if write.Code != http.StatusServiceUnavailable || write.Header().Get("Retry-After") == "" || write.Header().Get("X-Maintenance-Mode") != "true" || write.Header().Get("X-Maintenance-Reason") != "database_connection" {
		t.Fatalf("maintenance write response = status %d, headers %#v", write.Code, write.Header())
	}
	if !strings.Contains(write.Body.String(), `"error":"MAINTENANCE"`) || !strings.Contains(write.Body.String(), `"reason":"database_connection"`) {
		t.Fatalf("maintenance write body = %q", write.Body.String())
	}

	read := httptest.NewRecorder()
	handler.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/90210", nil))
	if nextCalls != 1 || read.Code != http.StatusOK {
		t.Fatalf("maintenance read reached next handler %d times with status %d", nextCalls, read.Code)
	}
}

func TestRuntimeDatabaseMaintenanceKeepsRequestIDInHeaderOnly(t *testing.T) {
	application, _ := newTestServer(t)
	application.SetRuntimeDatabaseMaintenance(RuntimeDatabaseMaintenance{Active: true, Since: time.Now().UTC()})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader("{}"))
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	application.Router().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || !validRequestUUID(response.Header().Get("X-Request-ID")) {
		t.Fatalf("maintenance response status/request ID = %d/%q", response.Code, response.Header().Get("X-Request-ID"))
	}
	if strings.Contains(response.Body.String(), `"request_id"`) {
		t.Fatalf("maintenance error envelope contains a request ID: %s", response.Body.String())
	}
}

func TestRuntimeDatabaseMaintenanceHealthUsesFixedLocalizedMessage(t *testing.T) {
	application, _ := newTestServer(t)
	now := time.Now().UTC()
	application.SetRuntimeDatabaseMaintenance(RuntimeDatabaseMaintenance{Active: true, Since: now})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "fr")
	response := httptest.NewRecorder()
	application.Router().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("maintenance health status = %d, want 503", response.Code)
	}
	var payload struct {
		Maintenance struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"maintenance"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode maintenance health response: %v", err)
	}
	if payload.Maintenance.Reason != "database_connection" || payload.Maintenance.Message != "La connexion à la base de données a échoué." {
		t.Fatalf("maintenance details = %#v", payload.Maintenance)
	}
}
