package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSelfHealthCheckUsesBoundTLSListenerAndAcceptsMaintenance(t *testing.T) {
	requestCount := 0
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestCount++
		if request.Method != http.MethodGet || request.URL.Path != "/mounted/api/v1/server/healthz" {
			t.Errorf("self-health request = %s %s", request.Method, request.URL.Path)
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	server.StartTLS()
	defer server.Close()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	bound := &http.Server{Addr: server.Listener.Addr().String()}
	if err := selfHealthCheck(context.Background(), []*http.Server{bound}, []bool{true}, "/mounted", "v1"); err != nil {
		t.Fatalf("maintenance response should succeed: %v", err)
	}
	if requestCount != 1 {
		t.Fatalf("self-health request count = %d, want 1", requestCount)
	}
}

func TestSelfHealthCheckRejectsUnexpectedStatusAndMissingListener(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	bound := &http.Server{Addr: server.Listener.Addr().String()}
	if err := selfHealthCheck(context.Background(), []*http.Server{bound}, []bool{false}, "/", "v1"); err == nil {
		t.Fatal("unexpected health status succeeded")
	}
	if err := selfHealthCheck(context.Background(), nil, nil, "/", "v1"); err == nil {
		t.Fatal("missing listener succeeded")
	}
}

func TestSelfHealthListenerAddressUsesLoopbackForBoundAddressFamily(t *testing.T) {
	for _, test := range []struct {
		name    string
		address string
		want    string
	}{
		{name: "specific IPv4", address: "192.0.2.10:8080", want: "127.0.0.1:8080"},
		{name: "wildcard IPv4", address: "0.0.0.0:8080", want: "127.0.0.1:8080"},
		{name: "specific IPv6", address: "[2001:db8::10]:8080", want: "[::1]:8080"},
		{name: "wildcard IPv6", address: "[::]:8080", want: "[::1]:8080"},
	} {
		t.Run(test.name, func(t *testing.T) {
			address, useTLS, err := selfHealthListenerAddress([]*http.Server{{Addr: test.address}}, []bool{false})
			if err != nil || useTLS || address != test.want {
				t.Fatalf("selfHealthListenerAddress() = %q, %t, %v; want %q, false, nil", address, useTLS, err, test.want)
			}
		})
	}
}
