package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/geoip"
)

func TestGeoIPPagePairsCallerAndLookupRoutes(t *testing.T) {
	server, _ := newTestServer(t, func(*config.ServerConfig) {})
	request := httptest.NewRequest(http.MethodGet, "/geoip?ip=10.0.0.1", nil)
	request.RemoteAddr = "192.0.2.1:43120"
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GeoIP page status/content type/cache = %d/%q/%q", response.Code, response.Header().Get("Content-Type"), response.Header().Get("Cache-Control"))
	}
	if strings.Contains(body, "server_pages.geoip") {
		t.Fatalf("GeoIP page contains an untranslated key: %s", body)
	}
	for _, value := range []string{"Your connection", "Look up an IP address", "192.0.2.1", "10.0.0.1", `method="get"`} {
		if !strings.Contains(body, value) {
			t.Fatalf("GeoIP page is missing %q: %s", value, body)
		}
	}
	assertPageConformance(t, "/geoip", body)

	invalid := httptest.NewRequest(http.MethodGet, "/geoip?ip=not-an-ip", nil)
	invalid.Header.Set("Accept", "text/html")
	invalidResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusBadRequest || !strings.Contains(invalidResponse.Body.String(), "Enter a valid IPv4 or IPv6 address.") {
		t.Fatalf("invalid lookup status/body = %d/%s", invalidResponse.Code, invalidResponse.Body.String())
	}
}

func TestGeoIPRegionRendersAcrossLocalizedPageRepresentations(t *testing.T) {
	for _, test := range []struct {
		language string
		label    string
	}{
		{language: "en", label: "Region"},
		{language: "es", label: "Región"},
		{language: "fr", label: "Région"},
		{language: "de", label: "Region"},
		{language: "it", label: "Regione"},
		{language: "ar", label: "المنطقة"},
	} {
		t.Run(test.language, func(t *testing.T) {
			location := &geoip.Location{IP: "8.8.8.8", Region: "California"}
			data := geoIPPageData{Lang: test.language, Result: location, HasLookup: true}
			request := httptest.NewRequest(http.MethodGet, "/geoip?ip=8.8.8.8", nil)
			html, err := renderPageTemplate(request, geoIPPageTemplate, "content", data)
			if err != nil {
				t.Fatal(err)
			}
			text := httptest.NewRecorder()
			writeGeoIPLocationText(text, test.language, "server_pages.geoip.result_heading", location)
			for _, output := range []string{string(html), text.Body.String()} {
				if !strings.Contains(output, test.label) || !strings.Contains(output, "California") {
					t.Fatalf("%s region output = %s", test.language, output)
				}
			}
		})
	}
}

func TestGeoIPPageNegotiatesJSONAndText(t *testing.T) {
	server, _ := newTestServer(t, func(*config.ServerConfig) {})
	for _, accept := range []string{"application/json", "text/plain"} {
		request := httptest.NewRequest(http.MethodGet, "/geoip?ip=10.0.0.1", nil)
		request.RemoteAddr = "192.0.2.1:43120"
		request.Header.Set("Accept", accept)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("Accept %q status = %d: %s", accept, response.Code, response.Body.String())
		}
		if accept == "application/json" {
			var payload struct {
				OK     bool           `json:"ok"`
				Data   map[string]any `json:"data"`
				Caller map[string]any `json:"caller"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if !payload.OK || payload.Caller["ip"] != "192.0.2.1" || payload.Data["ip"] != "10.0.0.1" {
				t.Fatalf("unexpected JSON payload: %+v", payload)
			}
			if !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("JSON content type = %q", response.Header().Get("Content-Type"))
			}
		} else if !strings.Contains(response.Body.String(), "IP address location") || !strings.Contains(response.Body.String(), "10.0.0.1") || !strings.Contains(response.Header().Get("Content-Type"), "text/plain") {
			t.Fatalf("plain text response = %q, content type %q", response.Body.String(), response.Header().Get("Content-Type"))
		}
	}
}
