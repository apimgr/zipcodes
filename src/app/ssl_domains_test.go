package app

import (
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestResolvedSSLDomainsUseStaticFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "domain.example.test,secondary.example.test")

	got := resolvedSSLDomains(nil)
	want := "domain.example.test,secondary.example.test"
	if strings.Join(got, ",") != want {
		t.Fatalf("TLS domains = %q, want %q", strings.Join(got, ","), want)
	}

	got = resolvedSSLDomains([]string{"certificate.example.test"})
	if len(got) != 1 || got[0] != "certificate.example.test" {
		t.Fatalf("explicit TLS domains = %#v", got)
	}
}

func TestTLSRenewalReloadTracksConfiguredDomains(t *testing.T) {
	previous := config.DefaultConfig()
	next := config.DefaultConfig()
	next.Server.SSL.LetsEncrypt.Domains = []string{"new.example.test"}
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("configured certificate-domain change did not reload renewal task")
	}
}
