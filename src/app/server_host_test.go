package app

import (
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestConfiguredServerHostOverridesResolvedDefaultForTLS(t *testing.T) {
	t.Setenv("DOMAIN", "domain.example.test,secondary.example.test")

	got := resolvedSSLDomains(nil, "operator.example.test")
	want := "operator.example.test,domain.example.test,secondary.example.test"
	if strings.Join(got, ",") != want {
		t.Fatalf("TLS domains = %q, want %q", strings.Join(got, ","), want)
	}

	got = resolvedSSLDomains(nil)
	if len(got) != 2 || got[0] != "domain.example.test" || got[1] != "secondary.example.test" {
		t.Fatalf("default TLS domains = %#v", got)
	}

	got = resolvedSSLDomains([]string{"certificate.example.test"}, "operator.example.test")
	if len(got) != 1 || got[0] != "certificate.example.test" {
		t.Fatalf("explicit TLS domains = %#v", got)
	}
}

func TestTLSRenewalReloadTracksConfiguredHost(t *testing.T) {
	previous := config.DefaultConfig()
	next := config.DefaultConfig()
	previous.Server.Host = "old.example.test"
	next.Server.Host = "new.example.test"
	if !sslRenewalReloadRequired(previous, next) {
		t.Fatal("configured host change did not reload certificate renewal task")
	}
}
