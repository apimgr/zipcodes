package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
)

func TestPrivacySignalsHonorConfigurationAndSuppressOptionalState(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close audit logger: %v", err)
		}
	})

	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Headers.HonorDNT = true
		cfg.Server.Privacy.Data.Sold = true
		cfg.Server.Tracking.Type = "simple"
	})
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Sec-GPC", "1")
	request.Header.Set("DNT", "1")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true, Analytics: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	for _, expected := range []string{"Global Privacy Control was received", "Do Not Track was received"} {
		if !strings.Contains(body, expected) {
			t.Errorf("privacy signal notice missing %q; alert=%t translation=%q", expected, strings.Contains(body, "alert-info"), i18n.T("en", "web.privacy.signal.gpc_notice", nil))
		}
	}
	if strings.Contains(body, `name="consent_analytics" value="true" checked`) || strings.Contains(body, `name="consent_preferences" value="true" checked`) {
		t.Fatal("honored privacy signals left optional consent checked")
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" || cookie.Name == "theme" || cookie.Name == "zipcodes_build" || cookie.Name == visitorFlashCookie {
			t.Fatalf("honored privacy signal persisted a non-essential cookie: %#v", cookie)
		}
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Sec-GPC", "1")
	request.Header.Set("DNT", "1")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true, Analytics: true})})
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if strings.Contains(response.Body.String(), "/server/tracking.js") {
		t.Fatal("honored privacy signals emitted behavioral analytics")
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "zipcodes_build" || cookie.Name == visitorFlashCookie {
			t.Fatalf("honored privacy signal persisted a non-essential cookie: %#v", cookie)
		}
	}

	audit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range []string{`"signal":"gpc"`, `"signal":"dnt"`} {
		if !strings.Contains(string(audit), `"event":"compliance.gpc_honored"`) || !strings.Contains(string(audit), signal) {
			t.Errorf("audit log missing privacy signal %s", signal)
		}
	}
}

func TestPrivacySignalOptOutSwitchesAreRespected(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Headers.HonorSecGPC = false
		cfg.Web.Headers.HonorDNT = false
	})
	request := httptest.NewRequest(http.MethodGet, "/server/preferences?lang=fr", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Sec-GPC", "1")
	request.Header.Set("DNT", "1")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true, Analytics: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	if strings.Contains(body, "Global Privacy Control was received") || strings.Contains(body, "Do Not Track was received") {
		t.Fatal("disabled privacy signals displayed a notice")
	}
	if !strings.Contains(body, `name="consent_analytics" value="true" checked`) {
		t.Fatal("disabled privacy signals suppressed configured analytics consent")
	}
	foundLanguageCookie := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" && cookie.Value == "fr" {
			foundLanguageCookie = true
		}
	}
	if !foundLanguageCookie {
		t.Fatal("disabled privacy signals prevented a consented language cookie")
	}
}

func TestDNTDoesNotSetCCPAOptOut(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Headers.HonorDNT = true
		cfg.Server.Privacy.Data.Sold = true
	})
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("DNT", "1")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want 200", response.Code)
	}
	if strings.Contains(response.Body.String(), `name="ccpa_opt_out" value="true" checked`) {
		t.Fatal("DNT was treated as a CCPA sale-or-sharing opt-out")
	}
}
