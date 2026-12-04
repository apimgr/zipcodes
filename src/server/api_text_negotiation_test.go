package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIRoutesNegotiateCanonicalTextRepresentations(t *testing.T) {
	instance, _ := newTestServer(t)
	for _, test := range []struct {
		name, path, accept, userAgent, contentType, bodyPart string
	}{
		{name: "plain text accept", path: "/api/v1/zipcodes/stats", accept: "text/plain", contentType: "text/plain; charset=utf-8", bodyPart: "OK: Retrieved successfully\ntotal_cities:"},
		{name: "txt suffix overrides JSON accept", path: "/api/v1/zipcodes/stats.txt", accept: "application/json", contentType: "text/plain; charset=utf-8", bodyPart: "OK: Retrieved successfully\ntotal_cities:"},
		{name: "curl gets text", path: "/api/v1/zipcodes/stats", accept: "*/*", userAgent: "curl/8.0", contentType: "text/plain; charset=utf-8", bodyPart: "OK: Retrieved successfully\ntotal_cities:"},
		{name: "text browser gets API text", path: "/api/v1/zipcodes/stats", accept: "text/html", userAgent: "Lynx/2.9.0", contentType: "text/plain; charset=utf-8", bodyPart: "OK: Retrieved successfully\ntotal_cities:"},
		{name: "explicit JSON beats curl", path: "/api/v1/zipcodes/stats", accept: "application/json", userAgent: "curl/8.0", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
		{name: "JSON media type matches exactly", path: "/api/v1/zipcodes/stats", accept: "Application/JSON; charset=utf-8", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
		{name: "JSONP is not JSON", path: "/api/v1/zipcodes/stats", accept: "application/jsonp", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
		{name: "JSON sequence is not JSON", path: "/api/v1/zipcodes/stats", accept: "application/json-seq", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
		{name: "zero quality JSON is absent for text browsers", path: "/api/v1/zipcodes/stats", accept: "application/json;q=0", userAgent: "Lynx/2.9.0", contentType: "text/plain; charset=utf-8", bodyPart: "OK: Retrieved successfully\ntotal_cities:"},
		{name: "JSON priority beats text quality", path: "/api/v1/zipcodes/stats", accept: "application/json;q=0.1, text/plain;q=1", userAgent: "curl/8.0", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
		{name: "unknown client defaults to JSON", path: "/api/v1/zipcodes/stats", contentType: "application/json; charset=utf-8", bodyPart: `"ok": true`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			if test.userAgent != "" {
				request.Header.Set("User-Agent", test.userAgent)
			}
			response := httptest.NewRecorder()
			instance.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", response.Code, response.Body.String())
			}
			if got := response.Header().Get("Content-Type"); got != test.contentType {
				t.Errorf("content type = %q, want %q", got, test.contentType)
			}
			if !strings.Contains(response.Body.String(), test.bodyPart) {
				t.Errorf("response body does not contain %q: %s", test.bodyPart, response.Body.String())
			}
			vary := strings.Join(response.Header().Values("Vary"), ",")
			if test.contentType == "text/plain; charset=utf-8" && (!strings.Contains(vary, "Accept") || !strings.Contains(vary, "User-Agent")) {
				t.Errorf("text response does not vary by Accept and User-Agent: %q", vary)
			}
		})
	}
}

func TestClientTypeDetectionMatchesSupportedUserAgents(t *testing.T) {
	for _, test := range []struct {
		name string
		ua   string
		want bool
	}{
		{name: "our cli prefix", ua: "zipcodes-cli/1.2.3", want: true},
		{name: "our cli embedded later", ua: "proxy zipcodes-cli/1.2.3", want: false},
		{name: "empty user agent", ua: "", want: false},
		{name: "ordinary browser", ua: "Mozilla/5.0", want: false},
	} {
		t.Run("our_cli_"+test.name, func(t *testing.T) {
			if got := isOurCLIClient(test.ua); got != test.want {
				t.Fatalf("isOurCLIClient(%q) = %t, want %t", test.ua, got, test.want)
			}
		})
	}

	for _, ua := range []string{"Lynx/2.9", "w3m/0.5", "Links (2.29)", "links/2.29", "ELinks/0.17", "Browsh/1.8", "Carbonyl/0.0.3", "NetSurf/3.11"} {
		if !isTextBrowser(ua) {
			t.Errorf("isTextBrowser(%q) = false, want true", ua)
		}
	}
	for _, ua := range []string{"", "Mozilla/5.0", "notlynx", "w3m-like"} {
		if isTextBrowser(ua) {
			t.Errorf("isTextBrowser(%q) = true, want false", ua)
		}
	}

	for _, ua := range []string{
		"curl/8.0", "Wget/1.21", "HTTPie/3.2", "xh/0.20", "hurl/4.0", "libcurl/8.0",
		"python-requests/2.31", "python-urllib/3.12", "python-httpx/0.27", "aiohttp/3.9", "urllib3/2.2",
		"Go-http-client/1.1", "go-resty/2.12", "fasthttp", "reqwest/0.12", "ureq/2.9", "hyper/1.2",
		"axios/1.7", "node-fetch/3.3", "undici", "superagent/9.0", "Deno/1.44", "Bun/1.1",
		"okhttp/4.12", "Apache-HttpClient/5.3", "Java/21", "GuzzleHttp/7.8", "libwww-perl/6.77", "lwp-trivial/6.77", "Faraday v2", "Dart/3.4", "WindowsPowerShell/5.1",
		"PostmanRuntime/7.39", "Insomnia/9.3", "bruno-runtime/1.20", "k6/0.52",
	} {
		if !isHTTPTool(ua) {
			t.Errorf("isHTTPTool(%q) = false, want true", ua)
		}
	}
	for _, ua := range []string{"", "Mozilla/5.0", "zipcodes-cli/1.0", "Lynx/2.9"} {
		if isHTTPTool(ua) {
			t.Errorf("isHTTPTool(%q) = true, want false", ua)
		}
	}

	for _, test := range []struct {
		ua   string
		want bool
	}{
		{ua: "curl/8.0", want: true},
		{ua: "zipcodes-cli/1.0"},
		{ua: "Lynx/2.9"},
		{ua: ""},
	} {
		if got := isNonInteractiveClient(test.ua); got != test.want {
			t.Errorf("isNonInteractiveClient(%q) = %t, want %t", test.ua, got, test.want)
		}
	}
}

func TestTextBrowsersReceiveNoJavaScriptPageShell(t *testing.T) {
	instance, _ := newTestServer(t)
	for _, ua := range []string{"Lynx/2.9", "Browsh/1.8", "NetSurf/3.11"} {
		t.Run(ua, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/search", nil)
			request.Header.Set("Accept", "*/*")
			request.Header.Set("User-Agent", ua)
			response := httptest.NewRecorder()
			instance.Router().ServeHTTP(response, request)
			body := response.Body.String()
			for _, forbidden := range []string{"<script", `rel="manifest"`, `data-worker=`, `id="toast-container"`, `id="update-banner"`} {
				if strings.Contains(body, forbidden) {
					t.Errorf("no-JavaScript page contains %q", forbidden)
				}
			}
			for _, required := range []string{`<main id="main-content" class="site-main">`, `method="get" action="/search"`, `class="site-footer"`} {
				if !strings.Contains(body, required) {
					t.Errorf("no-JavaScript page is missing %q", required)
				}
			}
		})
	}
	homeRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	homeRequest.Header.Set("Accept", "*/*")
	homeRequest.Header.Set("User-Agent", "Lynx/2.9")
	homeResponse := httptest.NewRecorder()
	instance.Router().ServeHTTP(homeResponse, homeRequest)
	if body := homeResponse.Body.String(); !strings.Contains(body, `<main id="main-content" class="site-main page-home">`) || strings.Contains(body, `method="get" action="/search"`) {
		t.Fatalf("text-browser homepage does not match the no-form homepage contract: %s", body)
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	instance.Router().ServeHTTP(response, request)
	if !strings.Contains(response.Body.String(), "<script") || !strings.Contains(response.Body.String(), `rel="manifest"`) {
		t.Fatal("ordinary browser did not receive the JavaScript-enabled page shell")
	}
}

func TestGraphQLMissingGETQueryUsesSpecifiedResponse(t *testing.T) {
	instance, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil)
	request.Header.Set("Accept", "application/graphql-response+json")
	response := httptest.NewRecorder()
	instance.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/graphql-response+json") {
		t.Fatalf("content type = %q", got)
	}
	if got := response.Body.String(); !strings.Contains(got, `"errors"`) || strings.Contains(got, `"data"`) || !strings.Contains(got, "Missing required query parameter: query") {
		t.Fatalf("missing-query response = %s", got)
	}
}
