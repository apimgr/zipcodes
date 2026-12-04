package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRequestAdmissionRejectsAtLimitAndReleasesCapacity(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Limits.MaxActiveRequests = 1
	srv := &Server{config: cfg}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	handler := srv.requestAdmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-entered
	if active := srv.activeRequests.Load(); active != 1 {
		t.Fatalf("active request count = %d, want 1", active)
	}

	rejected := httptest.NewRecorder()
	handler.ServeHTTP(rejected, httptest.NewRequest(http.MethodGet, "/", nil))
	if rejected.Code != http.StatusServiceUnavailable || rejected.Header().Get("Retry-After") != "1" {
		t.Fatalf("saturated response = %d with Retry-After %q, want 503 and 1", rejected.Code, rejected.Header().Get("Retry-After"))
	}
	close(release)
	<-firstDone
	if active := srv.activeRequests.Load(); active != 0 {
		t.Fatalf("active request count after completion = %d, want 0", active)
	}

	available := httptest.NewRecorder()
	handler.ServeHTTP(available, httptest.NewRequest(http.MethodGet, "/", nil))
	if available.Code != http.StatusNoContent {
		t.Fatalf("response after handler completed = %d, want 204", available.Code)
	}
}

func TestRequestAdmissionUsesReloadedLimit(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Limits.MaxActiveRequests = 1
	srv := &Server{config: cfg}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	handler := srv.requestAdmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-entered

	next := config.DefaultConfig()
	next.Server.Limits.MaxActiveRequests = 2
	srv.ApplyConfig(next)
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-entered

	close(release)
	<-firstDone
	<-secondDone
}

func TestRequestAdmissionRejectionKeepsSecurityHeadersAndMetrics(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Limits.MaxActiveRequests = 1
	cfg.Server.Metrics.Enabled = true
	srv := &Server{config: cfg, version: "test", commit: "test"}
	srv.activeRequests.Store(1)
	handler := srv.requestIDMiddleware(srv.corsMiddleware(srv.securityHeadersMiddleware(srv.metricsMiddleware(srv.requestAdmissionMiddleware(http.NotFoundHandler())))))
	before := testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues("GET", "unmatched", "503"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated response status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if response.Header().Get("X-Request-ID") == "" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("saturated response omitted standard headers: %#v", response.Header())
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("saturated response omitted error cache/robot policy: %#v", response.Header())
	}
	var body struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode saturated response: %v", err)
	}
	if body.Details["request_id"] != response.Header().Get("X-Request-ID") {
		t.Fatalf("error request ID = %v, response header = %q", body.Details["request_id"], response.Header().Get("X-Request-ID"))
	}
	if got := testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues("GET", "unmatched", "503")); got != before+1 {
		t.Fatalf("saturated response metric = %v, want %v", got, before+1)
	}
}
