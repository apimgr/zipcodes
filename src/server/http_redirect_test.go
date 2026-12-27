package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestHTTPRedirectMiddlewarePreservesRequestAndValidatesHost(t *testing.T) {
	s := &Server{}
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	handler := s.HTTPRedirectMiddleware(next, "8443", "api.example.test", []string{"api.example.test", "www.example.test"})

	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/a%2Fb?x=1&y=two", strings.NewReader("payload"))
	request.RemoteAddr = "203.0.113.8:1234"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusPermanentRedirect {
		t.Fatalf("status = %d, want 308", response.Code)
	}
	if got, want := response.Header().Get("Location"), "https://api.example.test:8443/a%2Fb?x=1&y=two"; got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}
	if called {
		t.Fatal("redirected request reached the HTTP handler")
	}

	request = httptest.NewRequest(http.MethodGet, "http://attacker.invalid/private", nil)
	request.Host = "attacker.invalid"
	request.RemoteAddr = "203.0.113.8:1234"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got, want := response.Header().Get("Location"), "https://api.example.test:8443/private"; got != want {
		t.Fatalf("untrusted Host Location = %q, want %q", got, want)
	}
}

func TestHTTPRedirectMiddlewareExemptions(t *testing.T) {
	s := &Server{}
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method == http.MethodPost && r.URL.Path == "/.well-known/acme-challenge/token" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Host == "service.onion" || r.Host == "service.b32.i2p" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := s.HTTPRedirectMiddleware(next, "443", "api.example.test", []string{"api.example.test"})

	cases := []struct {
		name       string
		url        string
		host       string
		remoteAddr string
	}{
		{name: "acme", url: "http://api.example.test/.well-known/acme-challenge/token", host: "api.example.test", remoteAddr: "203.0.113.8:1234"},
		{name: "loopback", url: "http://api.example.test/server/health", host: "api.example.test", remoteAddr: "[::1]:1234"},
		{name: "tor", url: "http://service.onion/", host: "service.onion", remoteAddr: "203.0.113.8:1234"},
		{name: "i2p", url: "http://service.b32.i2p/", host: "service.b32.i2p", remoteAddr: "203.0.113.8:1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			request := httptest.NewRequest(http.MethodGet, tc.url, nil)
			request.Host = tc.host
			request.RemoteAddr = tc.remoteAddr
			switch tc.name {
			case "tor":
				request = request.WithContext(context.WithValue(request.Context(), torRequestKey{}, tc.host))
			case "i2p":
				request = request.WithContext(context.WithValue(request.Context(), i2pRequestKey{}, tc.host))
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if !called || response.Code != http.StatusNoContent {
				t.Fatalf("exempt request status=%d called=%t", response.Code, called)
			}
			if location := response.Header().Get("Location"); location != "" {
				t.Fatalf("exempt request Location = %q", location)
			}
		})
	}
}

func TestHTTPRedirectMiddlewareOmitsDefaultHTTPSPortAndRejectsInvalidPort(t *testing.T) {
	s := &Server{}
	handler := s.HTTPRedirectMiddleware(http.NotFoundHandler(), "443", "2001:db8::1", []string{"[2001:db8::1]"})
	request := httptest.NewRequest(http.MethodGet, "http://[2001:db8::1]/path", nil)
	request.RemoteAddr = "203.0.113.8:1234"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got, want := response.Header().Get("Location"), "https://[2001:db8::1]/path"; got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}

	invalid := s.HTTPRedirectMiddleware(http.NotFoundHandler(), "bad", "api.example.test", []string{"api.example.test"})
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "http://api.example.test/path", nil)
	invalid.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("invalid HTTPS port status = %d, want next handler status", response.Code)
	}
}

func TestHTTPRedirectMiddlewareTracksReloadedCertificateDomains(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.SSL.LetsEncrypt.Domains = []string{"old.example.test"}
	s := &Server{config: cfg}
	handler := s.HTTPRedirectMiddleware(http.NotFoundHandler(), "8443", "api.example.test", cfg.Server.SSL.LetsEncrypt.Domains)

	request := httptest.NewRequest(http.MethodGet, "http://new.example.test/path", nil)
	request.Host = "new.example.test"
	request.RemoteAddr = "203.0.113.8:1234"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got, want := response.Header().Get("Location"), "https://api.example.test:8443/path"; got != want {
		t.Fatalf("unconfigured Host Location = %q, want %q", got, want)
	}

	next := config.DefaultConfig()
	next.Server.SSL.LetsEncrypt.Domains = []string{"new.example.test"}
	s.configMu.Lock()
	s.config = next
	s.configMu.Unlock()
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got, want := response.Header().Get("Location"), "https://new.example.test:8443/path"; got != want {
		t.Fatalf("reloaded configured Host Location = %q, want %q", got, want)
	}
}
