package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestGraphQLStoreFiltersRestrictedZIPRecords(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil)
	request = request.WithContext(contentpolicy.WithDenied(context.Background(), map[string]struct{}{"zipcode:90210": {}}))
	store := graphQLStore{request: request}
	got := store.filterZipcodes([]database.Zipcode{{Zip: "90210"}, {Zip: "10001"}})
	if len(got) != 1 || got[0].Zip != "10001" {
		t.Fatalf("GraphQL filtered ZIP records = %#v", got)
	}
}

func TestCountryRestrictionPrecedence(t *testing.T) {
	for _, test := range []struct {
		name     string
		settings config.GeoIPConfig
		country  string
		blocked  bool
	}{
		{name: "no restrictions", settings: config.GeoIPConfig{}, country: "CN", blocked: false},
		{name: "deny list blocks", settings: config.GeoIPConfig{DenyCountries: []string{"CN"}}, country: "CN", blocked: true},
		{name: "deny list allows other country", settings: config.GeoIPConfig{DenyCountries: []string{"CN"}}, country: "US", blocked: false},
		{name: "allow list blocks other country", settings: config.GeoIPConfig{DenyCountries: []string{"US"}, AllowCountries: []string{"CA"}}, country: "US", blocked: true},
		{name: "allow list takes precedence", settings: config.GeoIPConfig{DenyCountries: []string{"US"}, AllowCountries: []string{"CA"}}, country: "CA", blocked: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := countryBlocked(test.settings, test.country); got != test.blocked {
				t.Fatalf("countryBlocked() = %t, want %t", got, test.blocked)
			}
		})
	}
}

func TestGeoIPRequestPolicy(t *testing.T) {
	for _, test := range []struct {
		name     string
		settings config.GeoIPConfig
		tor      bool
		country  string
		blocked  bool
		selector string
	}{
		{name: "unknown default allows", country: "", selector: "UNKNOWN"},
		{name: "unknown can be denied", settings: config.GeoIPConfig{UnknownBehavior: "deny"}, country: "", blocked: true, selector: "UNKNOWN"},
		{name: "unknown deny does not block known country", settings: config.GeoIPConfig{UnknownBehavior: "deny"}, country: "US", selector: "US"},
		{name: "tor default allows", tor: true, selector: "TOR"},
		{name: "tor can be denied", settings: config.GeoIPConfig{TorBehavior: "deny"}, tor: true, blocked: true, selector: "TOR"},
		{name: "tor policy does not fall through to country list", settings: config.GeoIPConfig{TorBehavior: "allow", DenyCountries: []string{"US"}}, tor: true, blocked: false, selector: "TOR"},
		{name: "known denied country", settings: config.GeoIPConfig{DenyCountries: []string{"CN"}}, country: "cn", blocked: true, selector: "CN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			blocked, selector := geoIPRequestDenied(test.settings, test.tor, test.country)
			if blocked != test.blocked || selector != test.selector {
				t.Fatalf("geoIPRequestDenied() = (%t, %q), want (%t, %q)", blocked, selector, test.blocked, test.selector)
			}
		})
	}
}

func TestGeoIPContentSelectorExcludesPrivateAndUsesUnknownForUnlocatedClearnet(t *testing.T) {
	for _, test := range []struct {
		name     string
		clientIP string
		tor      bool
		country  string
		want     string
	}{
		{name: "private source is not looked up or restricted", clientIP: "10.0.0.5"},
		{name: "loopback source is not looked up or restricted", clientIP: "127.0.0.1"},
		{name: "IPv6 unique-local source is not looked up or restricted", clientIP: "fd00::1"},
		{name: "link-local source is not looked up or restricted", clientIP: "169.254.1.2"},
		{name: "public source with missing country", clientIP: "8.8.8.8", want: "UNKNOWN"},
		{name: "public source country is normalized", clientIP: "8.8.8.8", country: "us", want: "US"},
		{name: "Tor selector takes precedence", clientIP: "127.0.0.1", tor: true, want: "TOR"},
		{name: "missing client IP has no selector", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := geoIPContentSelector(test.clientIP, test.tor, test.country); got != test.want {
				t.Fatalf("geoIPContentSelector() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCountryRestrictionFailsOpenWithoutDataAndHonorsAllowlist(t *testing.T) {
	server := &Server{config: &config.ServerConfig{Server: config.ServerSettingsConfig{
		GeoIP:    config.GeoIPConfig{DenyCountries: []string{"US"}},
		Security: config.SecurityConfig{Allowlist: []config.AllowlistEntry{{CIDR: "8.8.8.8/32", Description: "monitor"}}},
	}}}
	called := false
	handler := server.geoIPCountryMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "8.8.8.8:443"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("allowlisted request = %d, next called=%t", response.Code, called)
	}

	server.config.Server.Security.Allowlist = nil
	called = false
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "8.8.4.4:443"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("missing-data request did not fail open: %d, next called=%t", response.Code, called)
	}
}
