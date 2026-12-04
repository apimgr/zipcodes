package app

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestWaitForUpdateReadinessProbesEveryBoundListener(t *testing.T) {
	listeners := make([]net.Listener, 0, 2)
	servers := make([]*http.Server, 0, 2)
	for range 2 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/server/healthz" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		})}
		listeners = append(listeners, listener)
		servers = append(servers, server)
		go func() { _ = server.Serve(listener) }()
	}
	t.Cleanup(func() {
		for _, server := range servers {
			_ = server.Close()
		}
	})
	if err := waitForUpdateReadiness(context.Background(), listeners, []bool{false, false}, ""); err != nil {
		t.Fatalf("readiness probe failed: %v", err)
	}
}

func TestWaitForUpdateReadinessRejectsUnavailableHealthResponse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := waitForUpdateReadiness(ctx, []net.Listener{listener}, []bool{false}, ""); err == nil {
		t.Fatal("readiness accepted an unavailable health response")
	}
}
