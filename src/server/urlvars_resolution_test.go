package server

import (
	"net/http/httptest"
	"testing"
)

func TestResolveFallbackHostUsesPART8Order(t *testing.T) {
	tests := []struct {
		name     string
		domain   string
		hostname string
		hostEnv  string
		ipv6     string
		ipv4     string
		want     string
	}{
		{name: "domain primary", domain: "public.example,secondary.example", hostname: "machine.example", want: "public.example"},
		{name: "os hostname before environment", hostname: "machine.example", hostEnv: "shell.example", want: "machine.example"},
		{name: "environment hostname", hostEnv: "shell.example", want: "shell.example"},
		{name: "ipv6 before ipv4", ipv6: "2001:4860:4860::8888", ipv4: "8.8.8.8", want: "2001:4860:4860::8888"},
		{name: "ipv4 fallback", ipv4: "8.8.8.8", want: "8.8.8.8"},
		{name: "localhost rejected", domain: "localhost", hostname: "localhost", hostEnv: "localhost", want: ""},
		{name: "private IPs rejected", ipv6: "fd00::1", ipv4: "192.168.1.2", want: ""},
		{name: "unresolved stays empty", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolveFallbackHost(test.domain, test.hostname, test.hostEnv, test.ipv6, test.ipv4); got != test.want {
				t.Fatalf("resolveFallbackHost() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAbsoluteURLDoesNotGuessAndFormatsIPv6(t *testing.T) {
	if got := absoluteURL("http", "", "", "", "/server/about"); got != "/server/about" {
		t.Fatalf("unresolved URL = %q, want a relative path", got)
	}
	if got := absoluteURL("http", "", "", "/base", "/server/about"); got != "/base/server/about" {
		t.Fatalf("unresolved URL with base = %q", got)
	}
	if got, ok := buildAbsoluteURL("http", "", "", "", "/server/about"); ok || got != "" {
		t.Fatalf("unresolved absolute URL = (%q, %v), want empty/false", got, ok)
	}
	if got := absoluteURL("https", "2001:4860:4860::8888", "8443", "/base", "/server/about"); got != "https://[2001:4860:4860::8888]:8443/base/server/about" {
		t.Fatalf("IPv6 absolute URL = %q", got)
	}
}

func TestURLResolutionRejectsLocalhostAndUsesRequestHost(t *testing.T) {
	if validURLHost("localhost") || validURLHost("LOCALHOST") {
		t.Fatal("localhost was accepted as a resolved public host")
	}
	t.Setenv("DOMAIN", "")
	request := httptest.NewRequest("GET", "http://request.example/server/about", nil)
	if got := reportingHost(request); got != "request.example" {
		t.Fatalf("reporting host = %q, want request host", got)
	}
}
