package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/overlay"
)

func TestTorVanityInternalRoutesAreLoopbackOnlyAndStartSearch(t *testing.T) {
	server, _ := newTestServer(t)
	manager, err := overlay.NewVanityManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server.SetTorVanityManager(manager)

	remote := httptest.NewRequest(http.MethodPost, "/server/tor/vanity/start", strings.NewReader(`{"prefix":"a"}`))
	remote.Header.Set("Content-Type", "application/json")
	remote.RemoteAddr = "203.0.113.25:41000"
	remoteResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(remoteResponse, remote)
	if remoteResponse.Code != http.StatusNotFound {
		t.Fatalf("remote vanity request status = %d, want 404", remoteResponse.Code)
	}

	unknown := httptest.NewRequest(http.MethodPost, "/server/tor/vanity/start", strings.NewReader(`{"prefix":"a","unexpected":true}`))
	unknown.Header.Set("Content-Type", "application/json")
	unknown.RemoteAddr = "127.0.0.1:41000"
	unknownResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(unknownResponse, unknown)
	if unknownResponse.Code != http.StatusBadRequest || !strings.Contains(unknownResponse.Body.String(), `"error": "BAD_REQUEST"`) {
		t.Fatalf("unknown vanity field response = %d %s", unknownResponse.Code, unknownResponse.Body.String())
	}

	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	prefix := overlay.TorOnionAddress(publicKey)[:1]
	request := httptest.NewRequest(http.MethodPost, "/server/tor/vanity/start", strings.NewReader(`{"prefix":"`+prefix+`","workers":1}`))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "127.0.0.1:41000"
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("vanity start response = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			State   string `json:"state"`
			Prefix  string `json:"prefix"`
			Workers int    `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Data.State != "running" || body.Data.Prefix != prefix || body.Data.Workers != 1 || strings.Contains(response.Body.String(), "secret_key") {
		t.Fatalf("vanity start response exposes invalid status or key material: %s", response.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for manager.Status().State == "running" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status := manager.Status()
	if status.State != "found" || len(status.Candidates) == 0 {
		t.Fatalf("search did not persist a candidate: %+v", status)
	}
	stop := httptest.NewRequest(http.MethodPost, "/server/tor/vanity/stop", strings.NewReader(`{}`))
	stop.Header.Set("Content-Type", "application/json")
	stop.RemoteAddr = "127.0.0.1:41000"
	stopResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(stopResponse, stop)
	if stopResponse.Code != http.StatusOK || !strings.Contains(stopResponse.Body.String(), `"stopped": false`) || !strings.Contains(stopResponse.Body.String(), status.Candidates[0]) {
		t.Fatalf("vanity stop response = %d %s", stopResponse.Code, stopResponse.Body.String())
	}
}

func TestTorVanityMethodMismatchIsUndiscoverable(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/tor/vanity/start", nil)
	request.RemoteAddr = "127.0.0.1:41000"
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("method mismatch status = %d, want 404", response.Code)
	}
}

func TestTorStatusInternalRouteIsLoopbackOnly(t *testing.T) {
	server, _ := newTestServer(t)
	server.SetTorState(false, "disabled", "")
	remote := httptest.NewRequest(http.MethodGet, "/server/tor/status", nil)
	remote.RemoteAddr = "203.0.113.25:41000"
	remoteResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(remoteResponse, remote)
	if remoteResponse.Code != http.StatusNotFound {
		t.Fatalf("remote Tor status response = %d, want 404", remoteResponse.Code)
	}

	local := httptest.NewRequest(http.MethodGet, "/server/tor/status", nil)
	local.RemoteAddr = "[::1]:41000"
	localResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(localResponse, local)
	if localResponse.Code != http.StatusOK || !strings.Contains(localResponse.Body.String(), `"state": "idle"`) || !strings.Contains(localResponse.Body.String(), `"running": false`) {
		t.Fatalf("local Tor status response = %d %s", localResponse.Code, localResponse.Body.String())
	}
	if strings.Contains(localResponse.Body.String(), `"pid"`) || strings.Contains(localResponse.Body.String(), `"onion_address"`) {
		t.Fatalf("disabled Tor status contains unavailable optional fields: %s", localResponse.Body.String())
	}
}

func TestTorValidateInternalRouteReportsConfigurationErrors(t *testing.T) {
	server, _ := newTestServer(t)
	server.config.Tor.Binary = "/no/such/tor"
	remote := httptest.NewRequest(http.MethodPost, "/server/tor/validate", nil)
	remote.RemoteAddr = "203.0.113.25:41000"
	remoteResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(remoteResponse, remote)
	if remoteResponse.Code != http.StatusNotFound {
		t.Fatalf("remote Tor validate response = %d, want 404", remoteResponse.Code)
	}
	local := httptest.NewRequest(http.MethodPost, "/server/tor/validate", strings.NewReader(`{}`))
	local.Header.Set("Content-Type", "application/json")
	local.RemoteAddr = "127.0.0.1:41000"
	localResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(localResponse, local)
	if localResponse.Code != http.StatusOK || !strings.Contains(localResponse.Body.String(), `"valid": false`) || !strings.Contains(localResponse.Body.String(), `"field": "tor.binary"`) {
		t.Fatalf("local Tor validate response = %d %s", localResponse.Code, localResponse.Body.String())
	}
}

func TestTorControlErrorsLocalizeAndRedactInternalDetails(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/server/tor/restart", nil)
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor failed: /var/lib/tor/private-key permission denied", nil)
	})).ServeHTTP(response, request)
	var body struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	want := i18n.T("es", "errors.service_unavailable", nil)
	if response.Code != http.StatusInternalServerError || body.OK || body.Error != "SERVER_ERROR" || body.Message != want {
		t.Fatalf("Spanish Tor control error = %d %+v, want %q", response.Code, body, want)
	}
	if strings.Contains(response.Body.String(), "/var/lib/tor/private-key") {
		t.Fatalf("Tor control error exposed an internal path: %s", response.Body.String())
	}
}
