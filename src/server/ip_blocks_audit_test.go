package server

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
)

func TestSecurityAuditFailureWarnsWithoutLoggingErrorDetails(t *testing.T) {
	previousWriter := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })

	warnSecurityAuditFailure("blocklist denial", errors.New("private audit path unavailable"))

	message := output.String()
	if !strings.Contains(message, "WARN could not record blocklist denial audit event") {
		t.Fatalf("audit failure warning = %q", message)
	}
	if strings.Contains(message, "private audit path unavailable") {
		t.Fatalf("audit warning disclosed internal error detail: %q", message)
	}
	output.Reset()
	warnSecurityAuditFailure("blocklist denial", nil)
	if output.Len() != 0 {
		t.Fatalf("successful audit append emitted a warning: %q", output.String())
	}
}

func TestRequestFloodAuditPersistsWhenAutoAlertIsDisabled(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close logging manager: %v", err)
		}
	})

	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	cfg := config.DefaultConfig()
	cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
	cfg.Server.RateLimit.GlobalBurst = 0
	cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
		RequestFlood: config.RequestFloodConfig{Multiplier: 1, Window: "1m", BlockDuration: "1h"},
		AutoBlockIP:  true,
		AutoAlert:    false,
	}
	var alerts int
	alert := func(string, string) { alerts++ }
	for index, wantFlood := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		r.RemoteAddr = "203.0.113.28:1234"
		gotFlood := blockRequestFlood(db, cfg, r, "read", cfg.Server.RateLimit.Read, time.Now().Add(time.Duration(index)*time.Second), alert)
		if gotFlood != wantFlood {
			t.Fatalf("request %d flood=%t, want %t", index+1, gotFlood, wantFlood)
		}
	}
	if alerts != 0 {
		t.Fatalf("alert callbacks=%d, want 0 with auto_alert disabled", alerts)
	}

	contents, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{`"event":"abuse.request_flood"`, `"event":"security.ip_blocked"`} {
		if !strings.Contains(string(contents), event) {
			t.Errorf("audit log does not contain %s: %s", event, contents)
		}
	}
}
