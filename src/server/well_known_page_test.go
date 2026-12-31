package server

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGPCWellKnownResourceAndOverviewMatchHonoredSignal(t *testing.T) {
	server, _ := newTestServer(t)
	server.buildDate = "2026-12-30T14:51:00Z"

	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/.well-known/gpc.json", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GPC status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("GPC Content-Type = %q", got)
	}
	var body gpcWellKnownResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode GPC response: %v", err)
	}
	if !body.GPC || body.LastUpdate != "2026-12-30" {
		t.Fatalf("GPC response = %+v", body)
	}

	overview := httptest.NewRecorder()
	server.Router().ServeHTTP(overview, httptest.NewRequest(http.MethodGet, "/server/well-known?entry=gpc", nil))
	if overview.Code != http.StatusOK {
		t.Fatalf("GPC overview status = %d, want %d: %s", overview.Code, http.StatusOK, overview.Body.String())
	}
	preview := html.UnescapeString(overview.Body.String())
	if !strings.Contains(preview, "/.well-known/gpc.json") || !strings.Contains(preview, `{"gpc":true,"lastUpdate":"2026-12-30"}`) {
		t.Fatalf("GPC overview omitted entry or exact response preview: %s", preview)
	}
}

func TestGPCWellKnownResourceIsAbsentWhenSignalIsNotHonored(t *testing.T) {
	server, _ := newTestServer(t)
	server.configSnapshot().Web.Headers.HonorSecGPC = false

	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/.well-known/gpc.json", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("disabled GPC status = %d, want %d", response.Code, http.StatusNotFound)
	}

	overview := httptest.NewRecorder()
	server.Router().ServeHTTP(overview, httptest.NewRequest(http.MethodGet, "/server/well-known?entry=gpc", nil))
	if overview.Code != http.StatusOK {
		t.Fatalf("disabled GPC overview status = %d, want %d", overview.Code, http.StatusOK)
	}
	if body := html.UnescapeString(overview.Body.String()); !strings.Contains(body, "/.well-known/gpc.json") || !strings.Contains(body, "Unavailable") {
		t.Fatalf("disabled GPC overview did not identify the unavailable entry: %s", body)
	}
}

func TestWellKnownOverviewPreviewsExactClearnetOverride(t *testing.T) {
	server, _ := newTestServer(t)
	dataDir := t.TempDir()
	server.SetDataDir(dataDir)
	if err := os.MkdirAll(filepath.Join(dataDir, "web", ".well-known"), 0o700); err != nil {
		t.Fatal(err)
	}
	const override = "Contact: marker@example.test\n"
	if err := os.WriteFile(filepath.Join(dataDir, "web", ".well-known", "security.txt"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "http://public.example.test/server/well-known?entry=security", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("overview status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	body := html.UnescapeString(response.Body.String())
	if !strings.Contains(body, override) {
		t.Fatalf("preview does not contain exact operator response %q: %s", override, body)
	}
	if !strings.Contains(body, "Operator data-directory override (clearnet only)") {
		t.Fatalf("clearnet source is not identified: %s", body)
	}

	onion := strings.Repeat("a", 56) + ".onion"
	server.SetTorState(true, "healthy", onion)
	overlayRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/server/well-known?entry=security", nil)
	overlayResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(overlayResponse, overlayRequest)
	if overlayResponse.Code != http.StatusOK {
		t.Fatalf("overlay overview status = %d, want %d", overlayResponse.Code, http.StatusOK)
	}
	if strings.Contains(html.UnescapeString(overlayResponse.Body.String()), "marker@example.test") {
		t.Fatal("overlay preview exposed the clearnet operator override")
	}
}

func TestWellKnownOverviewPreviewsOnlySubmittedHTTP01Token(t *testing.T) {
	server, _ := newTestServer(t)
	const token = "submitted_token-123"
	const expected = "challenge-response-for-submitted-token\n"
	server.SetWellKnownChallengeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/acme-challenge/"+token || r.Host != "public.example.test" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(expected))
	}))

	request := httptest.NewRequest(http.MethodGet, "http://public.example.test/server/well-known?entry=acme&token="+token, nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("overview status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	body := html.UnescapeString(response.Body.String())
	if !strings.Contains(body, expected) || !strings.Contains(body, "text/plain; charset=utf-8") {
		t.Fatalf("preview did not preserve submitted-token response: %s", body)
	}
	if strings.Contains(body, "another-token") {
		t.Fatal("overview exposed an unsubmitted challenge token")
	}
}

func TestWellKnownOverviewRejectsUnknownEntry(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "http://public.example.test/server/well-known?entry=unknown", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown entry status = %d, want %d", response.Code, http.StatusNotFound)
	}
}
