package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestTorHealthSnapshot(t *testing.T) {
	s := &Server{config: config.DefaultConfig()}
	if got := s.torHealthSnapshot(); got.Status != "disabled" || got.State != "no_provider" || got.Enabled || got.Running {
		t.Fatalf("default Tor health = %+v", got)
	}
	s.SetTorState(true, "bootstrapping", "")
	if got := s.torHealthSnapshot(); got.Status != "starting" || !got.Enabled || got.Running {
		t.Fatalf("bootstrapping Tor health = %+v", got)
	}
	s.SetTorState(true, "healthy", strings.Repeat("a", 56)+".onion")
	if got := s.torHealthSnapshot(); got.Status != "healthy" || got.State != "running" || !got.Running || got.Hostname != "" {
		t.Fatalf("healthy Tor health = %+v", got)
	}
	s.config.Tor.PublishAddress = true
	if got := s.torHealthSnapshot(); got.Status != "healthy" || !got.Running || got.Hostname == "" {
		t.Fatalf("exposed Tor health = %+v", got)
	}
	s.SetTorState(true, "unavailable", "")
	if got := s.torHealthSnapshot(); got.Status != "unavailable" || got.State != "error" || got.Running {
		t.Fatalf("unavailable Tor health = %+v", got)
	}
	s.SetTorState(false, "unavailable", "stale.onion")
	if got := s.torHealthSnapshot(); got.Status != "disabled" || got.Running || got.Hostname != "" {
		t.Fatalf("disabled Tor health = %+v", got)
	}
}

func TestTorRequestClassificationDoesNotDependOnPublication(t *testing.T) {
	for _, expose := range []bool{false, true} {
		t.Run(map[bool]string{false: "private", true: "published"}[expose], func(t *testing.T) {
			server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Tor.PublishAddress = expose
			})
			onion := strings.Repeat("c", 56) + ".onion"
			server.SetTorState(true, "starting", onion)

			request := httptest.NewRequest(http.MethodGet, "http://"+onion+"/", nil)
			classified := server.markTorRequest(request)
			if !isTorRequest(classified) {
				t.Fatal("runtime onion Host was not classified as Tor")
			}
			if expose {
				if got := server.torHealthSnapshot().Hostname; got != onion {
					t.Fatalf("published health hostname = %q, want %q", got, onion)
				}
			} else if got := server.torHealthSnapshot().Hostname; got != "" {
				t.Fatalf("private health hostname leaked: %q", got)
			}
		})
	}
}

func TestI2PHealthLifecycleContract(t *testing.T) {
	s := &Server{config: config.DefaultConfig()}
	address := strings.Repeat("b", 52) + ".b32.i2p"
	for _, tc := range []struct {
		name, state, wantState, wantStatus, provider string
		enabled, running                             bool
	}{
		{name: "disabled", state: "disabled", wantState: "disabled", wantStatus: "disabled", provider: "none"},
		{name: "no provider", state: "no_provider", wantState: "no_provider", wantStatus: "disabled", provider: "none"},
		{name: "starting", state: "starting", wantState: "starting", wantStatus: "starting", provider: "sam", enabled: true},
		{name: "building", state: "building", wantState: "building", wantStatus: "starting", provider: "i2pd", enabled: true},
		{name: "running", state: "running", wantState: "running", wantStatus: "healthy", provider: "sam", enabled: true, running: true},
		{name: "error", state: "error", wantState: "error", wantStatus: "unavailable", provider: "sam", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.SetI2PState(tc.enabled, tc.provider, tc.state, address)
			got := s.i2pHealthSnapshot()
			if got.State != tc.wantState || got.Status != tc.wantStatus || got.Enabled != tc.enabled || got.Running != tc.running || got.Provider != tc.provider {
				t.Fatalf("I2P state %q = %+v", tc.state, got)
			}
			if tc.running && got.Hostname != "" {
				t.Fatalf("I2P hostname exposed without opt-in: %q", got.Hostname)
			}
			s.config.I2P.PublishAddress = true
			if tc.running && s.i2pHealthSnapshot().Hostname != address {
				t.Fatal("exposed healthy I2P hostname was omitted")
			}
		s.config.I2P.PublishAddress = false
		})
	}
}

func TestTorRequestUsesNonIdentifyingRemoteAddress(t *testing.T) {
	s := &Server{}
	onion := strings.Repeat("b", 56) + ".onion"
	s.SetTorState(true, "healthy", onion)
	var remote string
	handler := s.torRequestMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		remote = r.RemoteAddr
		if !isTorRequest(r) {
			t.Fatal("onion host was not marked as a Tor request")
		}
	}))
	request := httptest.NewRequest(http.MethodGet, "http://"+onion+"/", nil)
	request.RemoteAddr = "127.0.0.1:49152"
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if remote != "tor" {
		t.Fatalf("Tor request RemoteAddr = %q, want sentinel tor", remote)
	}
	if got := requestIP(remote); got != "tor" {
		t.Fatalf("Tor client identity = %q, want tor", got)
	}
	circuitRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/", nil)
	circuitRequest.RemoteAddr = "[fc00::1234:5678:abcd:ef01]:80"
	circuitRequest.Header.Set("X-Forwarded-For", "203.0.113.9")
	circuitRequest = s.markTorRequest(circuitRequest)
	var circuitIdentity string
	var torRequest *http.Request
	s.trustedProxyMiddleware(s.torRequestMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		circuitIdentity, _ = r.Context().Value(torCircuitKey{}).(string)
		torRequest = r
		remote = r.RemoteAddr
	}))).ServeHTTP(httptest.NewRecorder(), circuitRequest)
	if circuitIdentity != "12345678abcdef01" || remote != "tor:12345678abcdef01" || requestIP(remote) != remote || contactClientIP(torRequest) != remote {
		t.Fatalf("Tor circuit identity context=%q remote=%q", circuitIdentity, remote)
	}
	if peer, _ := torRequest.Context().Value(originalPeerKey{}).(string); peer != "[fc00::1234:5678:abcd:ef01]:80" {
		t.Fatalf("Tor original peer = %q", peer)
	}
}
