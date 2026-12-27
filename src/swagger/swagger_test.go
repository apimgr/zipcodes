package swagger

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestServedOpenAPISpecUsesEmbeddedSupersetAndRequestURL(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://example.test/api/v2/server/swagger", nil)
	buildURL := func(_ *http.Request, path string) string {
		return "https://example.test" + path
	}
	cfg := config.DefaultConfig()
	cfg.Server.Healthz.Root.Enabled = true
	specification, err := ServedOpenAPISpec(request, "/api/v2", buildURL, true, cfg)
	if err != nil {
		t.Fatal(err)
	}
	servers, ok := specification["servers"].([]interface{})
	if !ok || len(servers) != 1 {
		t.Fatalf("servers = %#v", specification["servers"])
	}
	server, ok := servers[0].(map[string]interface{})
	if !ok || server["url"] != "https://example.test/api/v2" || server["description"] != "API v2" {
		t.Fatalf("request server = %#v", servers[0])
	}
	info := specification["info"].(map[string]interface{})
	contact := info["contact"].(map[string]interface{})
	if _, exists := contact["url"]; exists {
		t.Fatalf("Tor response exposed clearnet contact URL: %#v", contact)
	}
	paths := specification["paths"].(map[string]interface{})
	if _, exists := paths["/healthz"]; exists {
		t.Fatal("page-class root health alias appeared in served OpenAPI document")
	}
	for path := range paths {
		if strings.Contains(path, "metrics") || strings.Contains(path, "/debug/") {
			t.Errorf("internal route %q is in served OpenAPI document", path)
		}
	}
	if _, exists := paths["/zipcodes/{code}"]; !exists {
		t.Fatal("embedded ZIP lookup route is missing")
	}
	if _, err := url.Parse(server["url"].(string)); err != nil {
		t.Fatalf("generated server URL is invalid: %v", err)
	}
}

func TestServedOpenAPISpecOmitsServersWhenNoAbsoluteOriginResolves(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	specification, err := ServedOpenAPISpec(request, "/api/v1", func(_ *http.Request, path string) string {
		return path
	}, false, config.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := specification["servers"]; exists {
		t.Fatalf("OpenAPI servers = %#v, want omitted without an absolute origin", specification["servers"])
	}
}
