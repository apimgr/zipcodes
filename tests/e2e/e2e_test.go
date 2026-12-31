//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/css"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
	"gopkg.in/yaml.v3"
)

func baseURL(t *testing.T) string {
	t.Helper()
	base := strings.TrimRight(os.Getenv("E2E_BASE_URL"), "/")
	if base == "" {
		t.Fatal("E2E_BASE_URL is required")
	}
	return base
}

func get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL(t)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func wellKnownPreviewMatchesServedBody(t *testing.T, pageHTML string) {
	t.Helper()
	const open = `<pre class="code-block"><code>`
	const close = `</code></pre>`
	start := strings.Index(pageHTML, open)
	if start < 0 {
		t.Fatal("well-known preview body is missing")
	}
	start += len(open)
	end := strings.Index(pageHTML[start:], close)
	if end < 0 {
		t.Fatal("well-known preview body is not closed")
	}
	preview := html.UnescapeString(pageHTML[start : start+end])

	request, err := http.NewRequest(http.MethodGet, baseURL(t)+"/.well-known/llms.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	served, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("well-known body request returned %d", response.StatusCode)
	}
	if preview != string(served) {
		t.Fatal("well-known preview does not match the exact served body")
	}
}

func getWithBearer(t *testing.T, path, bearer string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL(t)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Authorization", "Bearer "+bearer)
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func operatorToken(t *testing.T) string {
	t.Helper()
	configDir := os.Getenv("E2E_CONFIG_DIR")
	if configDir == "" {
		t.Fatal("E2E_CONFIG_DIR is required")
	}
	data, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"operator_token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(data, &secrets); err != nil {
		t.Fatal(err)
	}
	if secrets.Server.Token == "" {
		t.Fatal("server operator token is missing from secrets.yml")
	}
	return secrets.Server.Token
}

func pauseE2EServer(t *testing.T) func() {
	t.Helper()
	pid, err := strconv.Atoi(os.Getenv("E2E_SERVER_PID"))
	if err != nil || pid < 1 {
		t.Fatal("E2E_SERVER_PID is required to simulate a server outage")
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("find E2E server process: %v", err)
	}
	if err := process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("pause E2E server process: %v", err)
	}
	resume := func() {
		if err := process.Signal(syscall.SIGCONT); err != nil {
			t.Errorf("resume E2E server process: %v", err)
		}
	}
	t.Cleanup(resume)
	return resume
}

func newBrowser(t *testing.T, noJS bool) (context.Context, context.CancelFunc) {
	return newBrowserWithTimeout(t, noJS, 45*time.Second)
}

func newBrowserWithTimeout(t *testing.T, noJS bool, timeout time.Duration) (context.Context, context.CancelFunc) {
	t.Helper()
	userDataDir := os.Getenv("E2E_CHROME_PROFILE")
	if userDataDir == "" {
		userDataDir = filepath.Join(os.TempDir(), "apimgr", "zipcodes-e2e-profile")
	}
	if err := os.MkdirAll(userDataDir, 0700); err != nil {
		t.Fatal(err)
	}
	profileDir, err := os.MkdirTemp(userDataDir, "browser-session-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profileDir) })
	options := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(os.Getenv("CHROME_BIN")),
		chromedp.UserDataDir(profileDir),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)
	allocator, cancelAllocator := chromedp.NewExecAllocator(context.Background(), options...)
	browser, cancelBrowser := chromedp.NewContext(allocator)
	ctx, cancelTimeout := context.WithTimeout(browser, timeout)
	if noJS {
		if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
			cancelTimeout()
			cancelBrowser()
			cancelAllocator()
			t.Fatal(err)
		}
	}
	return ctx, func() { cancelTimeout(); cancelBrowser(); cancelAllocator() }
}

func setBrowserDocument(ctx context.Context, html string) error {
	return chromedp.Evaluate(fmt.Sprintf(`document.body.innerHTML = new DOMParser().parseFromString(%q, 'text/html').body.innerHTML`, html), nil).Do(ctx)
}

func loadAppScript(ctx context.Context, scriptURL string) error {
	script := fmt.Sprintf(`typeof setSubmitFormBusy === 'function' ? true : new Promise((resolve, reject) => {
	  const element = document.createElement('script');
	  element.onload = () => resolve(typeof setSubmitFormBusy === 'function');
	  element.onerror = () => reject(new Error('app.js failed to load'));
	  element.src = %q;
	  document.head.append(element);
	})`, scriptURL)
	var loaded bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(script, &loaded, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		return err
	}
	if !loaded {
		return fmt.Errorf("app.js loaded without registering submit-state handling")
	}
	return nil
}

func TestTier1SSRZipSearch(t *testing.T) {
	response, html := get(t, "/search?q=90210")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	for _, required := range []string{"<title>", `name="viewport"`, `lang="en"`, "90210", "Beverly Hills", "<main"} {
		if !strings.Contains(html, required) {
			t.Errorf("SSR response is missing %q", required)
		}
	}
}

func TestTier1SSRStandardPagesAndUnknownRoute(t *testing.T) {
	for _, path := range []string{"/", "/search", "/geoip", "/me", "/healthz", "/server/about", "/server/help", "/server/healthz", "/server/privacy", "/server/terms", "/server/preferences", "/server/preferences/sync", "/server/preferences/tokens", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/dpo", "/server/help/mcp", "/server/docs/swagger", "/server/docs/graphql"} {
		t.Run(path, func(t *testing.T) {
			response, html := get(t, path)
			if response.StatusCode != http.StatusOK || !strings.Contains(html, "<main") || !strings.Contains(html, "<title>") {
				t.Fatalf("page response status=%d has_main=%v has_title=%v", response.StatusCode, strings.Contains(html, "<main"), strings.Contains(html, "<title>"))
			}
		})
	}
	response, _ := get(t, "/this-route-does-not-exist")
	if response.StatusCode != http.StatusNotFound {
		t.Errorf("unknown route status = %d, want 404", response.StatusCode)
	}
}

func TestTier1HealthPageAccessibleRefresh(t *testing.T) {
	noJSContext, cancelNoJS := newBrowser(t, true)
	defer cancelNoJS()
	if err := chromedp.Run(noJSContext, chromedp.Navigate(baseURL(t)+"/server/healthz?lang=fr"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	var noJSState struct {
		RefreshHref string `json:"refreshHref"`
		Countdown   bool   `json:"countdown"`
		LastChecked bool   `json:"lastChecked"`
	}
	if err := chromedp.Run(noJSContext, chromedp.Evaluate(`(() => ({refreshHref: document.querySelector('.health-refresh a')?.getAttribute('href') || '', countdown: !!document.querySelector('.auto-refresh'), lastChecked: !!document.querySelector('.health-refresh time[datetime]')}))()`, &noJSState)); err != nil {
		t.Fatal(err)
	}
	if noJSState.RefreshHref != "/server/healthz?lang=fr" || noJSState.Countdown || !noJSState.LastChecked {
		t.Fatalf("no-JavaScript refresh baseline = %+v", noJSState)
	}

	context, cancel := newBrowser(t, false)
	defer cancel()
	if err := chromedp.Run(context, chromedp.Navigate(baseURL(t)+"/server/healthz?lang=fr"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	var initial struct {
		Countdown string `json:"countdown"`
		Label     string `json:"label"`
		Pressed   string `json:"pressed"`
		Live      string `json:"live"`
	}
	if err := chromedp.Run(context, chromedp.Evaluate(`(() => { const line = document.querySelector('.auto-refresh'); const button = line?.querySelector('button'); const countdown = line?.querySelector('#countdown'); return {countdown: countdown?.textContent || '', label: button?.textContent || '', pressed: button?.getAttribute('aria-pressed') || '', live: countdown?.getAttribute('aria-live') || ''}; })()`, &initial)); err != nil {
		t.Fatal(err)
	}
	if initial.Countdown != "30" || initial.Label != "Suspendre" || initial.Pressed != "false" || initial.Live != "" {
		t.Fatalf("initial refresh control = %+v", initial)
	}
	if err := chromedp.Run(context, chromedp.Click(".auto-refresh button", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	var paused struct {
		Label   string `json:"label"`
		Pressed string `json:"pressed"`
		Stored  string `json:"stored"`
	}
	if err := chromedp.Run(context, chromedp.Evaluate(`(() => ({label: document.querySelector('.auto-refresh button')?.textContent || '', pressed: document.querySelector('.auto-refresh button')?.getAttribute('aria-pressed') || '', stored: sessionStorage.getItem('zipcodes_health_refresh_paused') || ''}))()`, &paused)); err != nil {
		t.Fatal(err)
	}
	if paused.Label != "Reprendre" || paused.Pressed != "true" || paused.Stored != "true" {
		t.Fatalf("paused refresh control = %+v", paused)
	}
	if err := chromedp.Run(context, chromedp.Navigate(baseURL(t)+"/server/healthz?lang=fr"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	var persistedPause string
	if err := chromedp.Run(context, chromedp.Evaluate(`document.querySelector('.auto-refresh button')?.getAttribute('aria-pressed') || ''`, &persistedPause)); err != nil {
		t.Fatal(err)
	}
	if persistedPause != "true" {
		t.Fatalf("previously paused visitor started with aria-pressed=%q, want true", persistedPause)
	}
	if err := chromedp.Run(context, chromedp.Evaluate(`sessionStorage.removeItem('zipcodes_health_refresh_paused')`, nil)); err != nil {
		t.Fatal(err)
	}
	if err := runCDP(context, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}).Do); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(context, chromedp.Navigate(baseURL(t)+"/server/healthz?lang=fr"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	var reducedMotionPressed string
	if err := chromedp.Run(context, chromedp.Evaluate(`document.querySelector('.auto-refresh button')?.getAttribute('aria-pressed') || ''`, &reducedMotionPressed)); err != nil {
		t.Fatal(err)
	}
	if reducedMotionPressed != "true" {
		t.Fatalf("reduced-motion visitor started with aria-pressed=%q, want true", reducedMotionPressed)
	}
}

func TestTier1SSRContactFormsByTypeAndLocale(t *testing.T) {
	response, chooser := get(t, "/server/contact?lang=es")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("contact chooser status=%d", response.StatusCode)
	}
	for _, expected := range []string{"lang=\"es\"", "Este formulario es solo", "Denunciar abuso", "Enviar un aviso DMCA", "Solicitar privacidad"} {
		if !strings.Contains(chooser, expected) {
			t.Errorf("localized contact chooser omitted %q", expected)
		}
	}
	for _, test := range []struct {
		typ    string
		want   []string
		forbid []string
	}{{"abuse", []string{`name="reported_url"`, `name="reason"`, "URL denunciada"}, []string{`name="copyrighted_work"`, `name="request_kind"`}}, {"dmca", []string{`name="copyrighted_work"`, `name="good_faith"`, `name="accuracy"`, `name="signature"`}, []string{`name="request_kind"`}}, {"privacy", []string{`name="request_kind"`, "Tipo de solicitud"}, []string{`name="reported_url"`, `name="good_faith"`}}} {
		t.Run(test.typ, func(t *testing.T) {
			response, html := get(t, "/server/contact?type="+test.typ+"&lang=es")
			if response.StatusCode != http.StatusOK || !strings.Contains(html, "<form") {
				t.Fatalf("%s contact form status=%d", test.typ, response.StatusCode)
			}
			for _, expected := range test.want {
				if !strings.Contains(html, expected) {
					t.Errorf("%s form omitted %q", test.typ, expected)
				}
			}
			for _, unexpected := range test.forbid {
				if strings.Contains(html, unexpected) {
					t.Errorf("%s form unexpectedly rendered %q", test.typ, unexpected)
				}
			}
		})
	}
	securityResponse, securityPage := get(t, "/server/security")
	if securityResponse.StatusCode != http.StatusOK {
		t.Fatalf("security page status=%d", securityResponse.StatusCode)
	}
	contactLink := regexp.MustCompile(`href="([^"]*/server/contact\?security_id=[^"]+)"`).FindStringSubmatch(securityPage)
	if len(contactLink) != 2 {
		t.Fatal("security page omitted the private contact form link")
	}
	parsed, err := url.Parse(contactLink[1])
	if err != nil {
		t.Fatalf("parse security contact link: %v", err)
	}
	response, securityForm := get(t, parsed.RequestURI()+"&lang=es")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("security contact form status=%d", response.StatusCode)
	}
	for _, expected := range []string{`name="security_id"`, `name="component"`, `name="summary"`, `name="steps"`, "Componente afectado", "Gravedad"} {
		if !strings.Contains(securityForm, expected) {
			t.Errorf("security contact form omitted %q", expected)
		}
	}
	for _, unexpected := range []string{`name="type"`, `name="subject"`, `name="message"`, `name="request_kind"`} {
		if strings.Contains(securityForm, unexpected) {
			t.Errorf("security form unexpectedly rendered %q", unexpected)
		}
	}
}

func TestTier1SSRThemedErrorsAndDebug500(t *testing.T) {
	response, html := get(t, "/this-route-does-not-exist")
	if response.StatusCode != http.StatusNotFound || !strings.Contains(html, "<main") || strings.Contains(html, "runtime/debug") {
		t.Fatalf("themed 404 response status=%d", response.StatusCode)
	}
	response, html = getWithBearer(t, "/debug/error500", operatorToken(t))
	if response.StatusCode != http.StatusInternalServerError || !strings.Contains(html, "<main") || strings.Contains(html, "runtime/debug") {
		t.Fatalf("debug 500 response status=%d", response.StatusCode)
	}
}

func TestTier1SSRFormValidationAndStaticAssets(t *testing.T) {
	response, html := get(t, "/search?zip=90210&radius=999999")
	if response.StatusCode != http.StatusOK || !strings.Contains(html, `aria-invalid="true"`) || !strings.Contains(html, `role="alert"`) {
		t.Fatalf("invalid search form did not render a server-side validation message: status=%d", response.StatusCode)
	}
	for _, asset := range []string{"/static/css/common.css", "/static/css/components.css", "/static/css/public.css", "/static/js/app.js", "/manifest.json", "/favicon.ico", "/sw.js"} {
		request, err := http.NewRequest(http.MethodGet, baseURL(t)+asset, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Errorf("GET %s: %v", asset, err)
			continue
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("asset %s status=%d", asset, response.StatusCode)
		}
	}
}

func TestTier1SSRInternalLinkCrawl(t *testing.T) {
	base := baseURL(t)
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	queue := []string{"/"}
	visited := map[string]bool{}
	linkPattern := regexp.MustCompile(`href=["']([^"'#]+)["']`)
	for len(queue) > 0 && len(visited) < 60 {
		path := queue[0]
		queue = queue[1:]
		if visited[path] || strings.HasPrefix(path, "//") || strings.HasPrefix(path, "http:") || strings.HasPrefix(path, "https:") {
			continue
		}
		visited[path] = true
		request, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Accept", "text/html")
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if response.StatusCode >= 400 {
			t.Errorf("internal link %s returned %d", path, response.StatusCode)
		}
		for _, match := range linkPattern.FindAllStringSubmatch(string(body), -1) {
			link, err := url.Parse(match[1])
			if err == nil && link.IsAbs() == false && link.Path != "" {
				queue = append(queue, link.RequestURI())
			}
		}
	}
	if len(visited) < 2 {
		t.Fatal("the homepage crawl found no internal links")
	}
}

func TestTier1OwnerTokenAPILifecycle(t *testing.T) {
	base := baseURL(t) + "/api/v1/server/preferences/tokens"
	client := &http.Client{Timeout: 30 * time.Second}
	request := func(method, path, bearer, body string) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Accept-Encoding", "identity")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var data map[string]any
		if err := json.NewDecoder(res.Body).Decode(&data); err != nil && res.StatusCode < http.StatusBadRequest {
			t.Fatalf("decode token API response: status=%d content_type=%q content_encoding=%q: %v", res.StatusCode, res.Header.Get("Content-Type"), res.Header.Get("Content-Encoding"), err)
		}
		return res, data
	}
	response, _ := request(http.MethodGet, "", "", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing owner token status=%d", response.StatusCode)
	}
	response, _ = request(http.MethodGet, "", "invalid-owner-token", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid owner token status=%d", response.StatusCode)
	}
	response, payload := request(http.MethodPost, "/primary", "", "{}")
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("issue primary status=%d body=%v", response.StatusCode, payload)
	}
	primary := payloadToken(payload)
	if primary == "" {
		t.Fatalf("primary token missing from issuance response: payload=%v", payload)
	}
	defer func() {
		last4 := primary[len(primary)-4:]
		request(http.MethodDelete, "/primary", primary, `{"confirm":"`+last4+`"}`)
	}()
	response, _ = request(http.MethodPost, "/primary", primary, "{}")
	if response.StatusCode != http.StatusConflict {
		t.Errorf("repeat primary issuance status=%d, want 409", response.StatusCode)
	}
	response, payload = request(http.MethodPost, "", primary, `{"name":"e2e-linked","expires":"never"}`)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("linked token create status=%d body=%v", response.StatusCode, payload)
	}
	linked := payloadLinkedToken(payload)
	response, payload = request(http.MethodGet, "", primary, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("list tokens status=%d", response.StatusCode)
	}
	data, _ := payload["data"].(map[string]any)
	tokenList, _ := data["linked"].([]any)
	primaryLast4 := primary[len(primary)-4:]
	linkedLast4 := linked[len(linked)-4:]
	var linkedID string
	for _, item := range tokenList {
		token, _ := item.(map[string]any)
		if token["name"] == "e2e-linked" {
			linkedID = fmt.Sprint(token["id"])
		}
	}
	if primaryLast4 == "" || linkedID == "" || linkedLast4 == "" {
		t.Fatal("primary or linked token metadata missing")
	}
	response, payload = request(http.MethodPost, "/"+linkedID+"/reveal", primary, "{}")
	if response.StatusCode != http.StatusOK || payloadLinkedToken(payload) != linked {
		t.Fatalf("linked token reveal status=%d", response.StatusCode)
	}
	response, payload = request(http.MethodPatch, "/"+linkedID, primary, `{"name":"e2e-renamed","expires":"7d"}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("linked token update status=%d body=%v", response.StatusCode, payload)
	}
	response, payload = request(http.MethodGet, "", primary, "")
	tokenList, _ = payload["data"].(map[string]any)["linked"].([]any)
	updated := false
	for _, item := range tokenList {
		token, _ := item.(map[string]any)
		if token["name"] == "e2e-renamed" && token["expires_at"] != nil {
			updated = true
		}
	}
	if !updated {
		t.Fatal("linked token rename or expiry update was not persisted")
	}
	response, payload = request(http.MethodPost, "/"+linkedID+"/rotate", primary, `{"confirm":"`+linkedLast4+`"}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("linked token rotation status=%d body=%v", response.StatusCode, payload)
	}
	rotatedLinked := payloadLinkedToken(payload)
	response, _ = request(http.MethodGet, "", linked, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("old linked token after rotation status=%d, want 401", response.StatusCode)
	}
	response, _ = request(http.MethodGet, "", rotatedLinked, "")
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("rotated linked token management status=%d, want 403", response.StatusCode)
	}
	response, payload = request(http.MethodPost, "/primary/rotate", primary, `{"confirm":"`+primaryLast4+`"}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("primary token rotation status=%d body=%v", response.StatusCode, payload)
	}
	rotatedPrimary := payloadToken(payload)
	response, _ = request(http.MethodGet, "", primary, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("old primary token after rotation status=%d, want 401", response.StatusCode)
	}
	response, _ = request(http.MethodGet, "", rotatedLinked, "")
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("linked token lost access validity after primary rotation: %d", response.StatusCode)
	}
	primary = rotatedPrimary

	mcpRequest, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(base, "/server/preferences/tokens")+"/server/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	mcpRequest.Header.Set("Content-Type", "application/json")
	mcpRequest.Header.Set("Accept", "application/json, text/event-stream")
	mcpRequest.Header.Set("MCP-Protocol-Version", "2026-07-28")
	mcpRequest.Header.Set("Mcp-Method", "tools/list")
	mcpResponse, err := client.Do(mcpRequest)
	if err != nil {
		t.Fatal(err)
	}
	mcpResponse.Body.Close()
	if mcpResponse.StatusCode != http.StatusUnauthorized {
		t.Errorf("MCP request without token status=%d, want 401", mcpResponse.StatusCode)
	}
	for index, credential := range []string{primary, rotatedLinked} {
		mcpURL := strings.TrimSuffix(base, "/server/preferences/tokens") + "/server/mcp"
		listResponse, listBody := mcpCall(t, client, mcpURL, credential, "tools/list", "", nil)
		if listResponse.StatusCode != http.StatusOK {
			t.Errorf("MCP tools/list with valid owner credential status=%d", listResponse.StatusCode)
			continue
		}
		toolName, arguments := selectZipLookupTool(t, listBody)
		if index == 0 {
			missingResponse, _ := mcpCall(t, client, mcpURL, "", "tools/call", toolName, arguments)
			if missingResponse.StatusCode != http.StatusUnauthorized {
				t.Errorf("MCP tools/call without credential status=%d, want 401", missingResponse.StatusCode)
			}
			invalidResponse, _ := mcpCall(t, client, mcpURL, "invalid-owner-token", "tools/call", toolName, arguments)
			if invalidResponse.StatusCode != http.StatusUnauthorized {
				t.Errorf("MCP tools/call with invalid credential status=%d, want 401", invalidResponse.StatusCode)
			}
		}
		callResponse, callBody := mcpCall(t, client, mcpURL, credential, "tools/call", toolName, arguments)
		if callResponse.StatusCode != http.StatusOK {
			t.Errorf("MCP tools/call with valid owner credential status=%d body=%s", callResponse.StatusCode, callBody)
		}
		var callResult struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(callBody, &callResult); err != nil || callResult.Result.IsError {
			t.Errorf("MCP tools/call failed for valid credential: %s", callBody)
		}
	}
	for _, test := range []struct {
		method string
		path   string
		body   string
		status int
	}{
		{http.MethodGet, "", "", http.StatusForbidden},
		{http.MethodPost, "", `{"name":"linked-forbidden","expires":"never"}`, http.StatusForbidden},
		{http.MethodPost, "/primary", "{}", http.StatusConflict},
		{http.MethodPost, "/primary/reveal", "{}", http.StatusForbidden},
		{http.MethodPost, "/primary/rotate", `{"confirm":"0000"}`, http.StatusForbidden},
		{http.MethodDelete, "/primary", `{"confirm":"0000"}`, http.StatusForbidden},
		{http.MethodPost, "/" + linkedID + "/reveal", "{}", http.StatusForbidden},
		{http.MethodPost, "/" + linkedID + "/rotate", `{"confirm":"0000"}`, http.StatusForbidden},
		{http.MethodPatch, "/" + linkedID, `{"name":"forbidden","expiry":"never"}`, http.StatusForbidden},
		{http.MethodDelete, "/" + linkedID, "", http.StatusForbidden},
	} {
		result, _ := request(test.method, test.path, rotatedLinked, test.body)
		if result.StatusCode != test.status {
			t.Errorf("linked credential %s %s status=%d, want %d", test.method, test.path, result.StatusCode, test.status)
		}
	}
	response, payload = request(http.MethodDelete, "/"+linkedID, primary, "")
	if response.StatusCode != http.StatusOK {
		t.Errorf("linked token revoke status=%d body=%v", response.StatusCode, payload)
	}
	response, _ = request(http.MethodGet, "", rotatedLinked, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("revoked linked token status=%d, want 401", response.StatusCode)
	}
}

func payloadToken(payload map[string]any) string {
	data, _ := payload["data"].(map[string]any)
	token, _ := data["owner_token"].(string)
	return token
}

func payloadLinkedToken(payload map[string]any) string {
	data, _ := payload["data"].(map[string]any)
	token, _ := data["linked_token"].(string)
	return token
}

func mcpCall(t *testing.T, client *http.Client, endpoint, bearer, method, name string, arguments map[string]any) (*http.Response, []byte) {
	t.Helper()
	params := map[string]any{"_meta": map[string]string{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}}
	if method == "tools/call" {
		params["name"] = name
		params["arguments"] = arguments
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 10, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2026-07-28")
	request.Header.Set("Mcp-Method", method)
	if method == "tools/call" {
		request.Header.Set("Mcp-Name", name)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: response.StatusCode}, responseBody
}

func selectZipLookupTool(t *testing.T, responseBody []byte) (string, map[string]any) {
	t.Helper()
	var response struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]map[string]any `json:"properties"`
					Required   []string                  `json:"required"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(responseBody, &response); err != nil {
		t.Fatalf("decode MCP tool list: %v", err)
	}
	for _, tool := range response.Result.Tools {
		if !strings.Contains(strings.ToLower(tool.Name), "zip") {
			continue
		}
		arguments := make(map[string]any, len(tool.InputSchema.Required))
		for _, key := range tool.InputSchema.Required {
			property := tool.InputSchema.Properties[key]
			switch strings.ToLower(key) {
			case "zip", "zipcode", "code", "q", "query":
				arguments[key] = "90210"
			case "city":
				arguments[key] = "Beverly Hills"
			case "state":
				arguments[key] = "CA"
			case "radius":
				arguments[key] = 10
			case "lat", "latitude":
				arguments[key] = 34.0901
			case "lng", "lon", "longitude":
				arguments[key] = -118.4065
			default:
				switch property["type"] {
				case "integer", "number":
					arguments[key] = 1
				case "boolean":
					arguments[key] = false
				default:
					arguments[key] = "90210"
				}
			}
		}
		return tool.Name, arguments
	}
	t.Fatal("MCP tool list contains no ZIP lookup operation")
	return "", nil
}

func TestTier2NoJavaScriptSearchForm(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	var initial, result string
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/search"),
		chromedp.OuterHTML("html", &initial),
		chromedp.SetValue("#search-query", "90210"),
		chromedp.Click(`form[action="/search"] button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.OuterHTML("html", &result),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(initial, `action="/search"`) || !strings.Contains(result, "Beverly Hills") {
		t.Fatalf("no-JS native search did not render ZIP results")
	}
	_, result = get(t, "/search?zip=90210&radius=999999")
	if !strings.Contains(result, `aria-invalid="true"`) || !strings.Contains(result, `role="alert"`) {
		t.Fatal("no-JS invalid search did not render its validation message")
	}
}

func TestTier2NoJavaScriptWellKnownEntryPreview(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	var pageURL, html string
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/well-known"),
		chromedp.WaitVisible("#well-known-entry", chromedp.ByID),
		chromedp.SetValue("#well-known-entry", "llms", chromedp.ByID),
		chromedp.Click(`section[aria-labelledby="well-known-preview"] button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &html),
	)
	if err != nil {
		t.Fatalf("no-JS well-known selection and preview failed: %v", err)
	}
	if !strings.Contains(pageURL, "entry=llms") || !strings.Contains(html, `option value="llms" selected`) {
		t.Fatalf("no-JS selection did not preserve the chosen entry: URL=%q", pageURL)
	}
	if !strings.Contains(html, `<pre class="code-block">`) || strings.Contains(html, `name="token"`) {
		t.Fatal("no-JS well-known selection did not render its body preview without a challenge token field")
	}
	wellKnownPreviewMatchesServedBody(t, html)
}

func TestTier3BannerDismissRateLimitRestoresSubmitState(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	pageHTML := `<!doctype html><html><body>
<div class="site-banner"><form class="site-banner-dismiss" method="post" action="https://example.invalid/server/announcements/dismiss">
<input type="hidden" name="id" value="notice">
<button id="dismiss" class="btn" type="submit" data-loading-text="Sending">Dismiss</button></form></div></body></html>`
	var first, retry struct {
		Attempts     int    `json:"attempts"`
		Busy         bool   `json:"busy"`
		AriaDisabled bool   `json:"ariaDisabled"`
		Disabled     bool   `json:"disabled"`
		Text         string `json:"text"`
	}
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/about"),
		chromedp.ActionFunc(func(ctx context.Context) error { return setBrowserDocument(ctx, pageHTML) }),
		chromedp.ActionFunc(func(ctx context.Context) error { return loadAppScript(ctx, baseURL(t)+"/static/js/app.js") }),
		chromedp.Evaluate(`window.fetchAttempts = 0; window.fetch = async () => { window.fetchAttempts++; await new Promise(resolve => setTimeout(resolve, 150)); return new Response('', {status: 429}); };`, nil),
		chromedp.WaitVisible("#dismiss", chromedp.ByID),
		chromedp.Click("#dismiss"),
		chromedp.Sleep(30*time.Millisecond),
		chromedp.Evaluate(`(() => { const button = document.querySelector('#dismiss'); return {attempts: window.fetchAttempts, busy: button.getAttribute('aria-busy') === 'true', ariaDisabled: button.getAttribute('aria-disabled') === 'true', disabled: button.disabled, text: button.textContent}; })()`, &first),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate(`(() => { const button = document.querySelector('#dismiss'); return {attempts: window.fetchAttempts, busy: button.hasAttribute('aria-busy'), ariaDisabled: button.hasAttribute('aria-disabled'), disabled: button.disabled, text: button.textContent}; })()`, &retry),
		chromedp.Click("#dismiss"),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate(`(() => { const button = document.querySelector('#dismiss'); return {attempts: window.fetchAttempts, busy: button.hasAttribute('aria-busy'), ariaDisabled: button.hasAttribute('aria-disabled'), disabled: button.disabled, text: button.textContent}; })()`, &retry),
	)
	if err != nil {
		t.Fatalf("banner dismiss rate-limit flow failed: %v", err)
	}
	if first.Attempts != 1 || !first.Busy || !first.AriaDisabled || first.Disabled || first.Text != "Sending" {
		t.Fatalf("in-flight submit state = %#v, want one attempt, busy, aria-disabled, enabled, and loading text", first)
	}
	if retry.Attempts != 2 || retry.Busy || retry.AriaDisabled || retry.Disabled || retry.Text != "Dismiss" {
		t.Fatalf("retry submit state = %#v, want two attempts and restored button", retry)
	}
}

func TestTier3SubmitLockBlocksRepeatedFormSubmission(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	pageHTML := `<!doctype html><html><body>
<form method="post" action="https://example.invalid/server/preferences">
<button id="save" class="btn" type="submit" data-loading-text="Saving">Save</button></form></body></html>`
	var submitted, restored struct {
		Count        int    `json:"count"`
		Busy         bool   `json:"busy"`
		AriaDisabled bool   `json:"ariaDisabled"`
		Disabled     bool   `json:"disabled"`
		Text         string `json:"text"`
	}
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/about"),
		chromedp.ActionFunc(func(ctx context.Context) error { return setBrowserDocument(ctx, pageHTML) }),
		chromedp.ActionFunc(func(ctx context.Context) error { return loadAppScript(ctx, baseURL(t)+"/static/js/app.js") }),
		chromedp.Evaluate(`window.acceptedSubmits = 0; document.querySelector('form').addEventListener('submit', event => { if (!event.defaultPrevented) window.acceptedSubmits++; event.preventDefault(); });`, nil),
		chromedp.WaitVisible("#save", chromedp.ByID),
		chromedp.Evaluate(`(() => { const form = document.querySelector('form'); const button = document.querySelector('#save'); form.requestSubmit(button); form.requestSubmit(button); return {count: window.acceptedSubmits, busy: button.getAttribute('aria-busy') === 'true', ariaDisabled: button.getAttribute('aria-disabled') === 'true', disabled: button.disabled, text: button.textContent}; })()`, &submitted),
		chromedp.Evaluate(`window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted: true})); (() => { const button = document.querySelector('#save'); return {count: window.acceptedSubmits, busy: button.hasAttribute('aria-busy'), ariaDisabled: button.hasAttribute('aria-disabled'), disabled: button.disabled, text: button.textContent}; })()`, &restored),
	)
	if err != nil {
		t.Fatalf("submit-lock browser flow failed: %v", err)
	}
	if submitted.Count != 1 || !submitted.Busy || !submitted.AriaDisabled || submitted.Disabled || submitted.Text != "Saving" {
		t.Fatalf("first-submit state = %#v, want one accepted submit and an enabled busy button", submitted)
	}
	if restored.Count != 1 || restored.Busy || restored.AriaDisabled || restored.Disabled || restored.Text != "Save" {
		t.Fatalf("restored submit state = %#v, want one accepted submit and a ready button", restored)
	}
}

func TestTier2NoJavaScriptContactReviewAndEdit(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(780, 812)); err != nil {
		t.Fatal(err)
	}
	type observedRequest struct {
		method string
		url    string
	}
	requests := make(chan observedRequest, 64)
	chromedp.ListenTarget(ctx, func(event any) {
		request, ok := event.(*network.EventRequestWillBeSent)
		if !ok {
			return
		}
		parsed, err := url.Parse(request.Request.URL)
		if err != nil || parsed.Path != "/server/contact" {
			return
		}
		select {
		case requests <- observedRequest{method: request.Request.Method, url: request.Request.URL}:
		default:
		}
	})
	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		t.Fatal(err)
	}
	base := baseURL(t)
	var initial string
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/server/contact?type=abuse"), chromedp.WaitReady("body", chromedp.ByQuery), chromedp.OuterHTML("html", &initial)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(initial, `name="reported_url"`) || !strings.Contains(initial, `name="captcha_answer"`) {
		t.Fatal("contact form did not render the abuse fields and simple CAPTCHA")
	}
	answer, err := simpleCaptchaAnswer(initial)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"#contact-name":         "E2E Reporter",
		"#contact-email":        "reporter@example.test",
		"#contact-reported_url": base + "/server/privacy",
		"#contact-reason":       "terms_violation",
		"#contact-subject":      "E2E report subject",
		"#contact-message":      "E2E report details",
		"#captcha-answer":       answer,
	}
	var actions []chromedp.Action
	for selector, value := range values {
		actions = append(actions, chromedp.SetValue(selector, value))
	}
	var submittedAnswer, submittedCaptchaID string
	actions = append(actions, chromedp.Sleep(4*time.Second), chromedp.Value("#captcha-answer", &submittedAnswer), chromedp.Value(`input[name="captcha_id"]`, &submittedCaptchaID), chromedp.Click(`form[action="/server/contact"] button[type="submit"]`), chromedp.Sleep(250*time.Millisecond), chromedp.OuterHTML("html", &initial))
	if err := chromedp.Run(ctx, actions...); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`class="contact-review"`, "reporter@example.test", "E2E report subject", `name="review_token"`, `name="confirmed"`, `id="contact-edit"`} {
		if !strings.Contains(initial, expected) {
			question := regexp.MustCompile(`(?i)what is [^<]+`).FindString(initial)
			t.Fatalf("no-JS contact submission did not render the review step; missing %q (question=%q answer=%q captcha_id_present=%v): %s", expected, question, submittedAnswer, submittedCaptchaID != "", initial)
		}
	}
	if strings.Contains(initial, `name="captcha_answer"`) || strings.Contains(initial, `name="captcha_id"`) {
		t.Fatal("contact review repeated the CAPTCHA instead of carrying the signed review token")
	}
	var edited string
	for len(requests) > 0 {
		<-requests
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`#contact-edit button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.OuterHTML("html", &edited),
	); err != nil {
		t.Fatal(err)
	}
	var editRequests []observedRequest
	for len(requests) > 0 {
		editRequests = append(editRequests, <-requests)
	}
	if len(editRequests) == 0 || editRequests[len(editRequests)-1].method != http.MethodPost {
		t.Fatalf("no-JS contact Edit request = %#v, want POST /server/contact", editRequests)
	}
	for _, expected := range []string{`id="edit-name"`, `E2E Reporter</textarea>`, `id="edit-message"`, `E2E report details</textarea>`, `name="captcha_answer"`} {
		if !strings.Contains(edited, expected) {
			t.Fatalf("no-JS contact Edit did not preserve values or issue a fresh challenge; missing %q: %s", expected, edited)
		}
	}
	var retry string
	if err := chromedp.Run(ctx, chromedp.SetValue("#captcha-answer", "x"), chromedp.Sleep(4*time.Second), chromedp.Click(`form[action="/server/contact"] button[type="submit"]`), chromedp.Sleep(250*time.Millisecond), chromedp.OuterHTML("html", &retry)); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`role="alert"`, `data-field="captcha"`, `name="form_token"`, `name="captcha_id"`, `name="captcha_answer"`} {
		if !strings.Contains(retry, expected) {
			t.Fatalf("invalid no-JS contact CAPTCHA did not render a retry form; missing %q: %s", expected, retry)
		}
	}
}

func simpleCaptchaAnswer(markup string) (string, error) {
	question := regexp.MustCompile(`(?i)what is\s+([0-9]+)\s*([+\-×x*])\s*([0-9]+)\?`).FindStringSubmatch(markup)
	if len(question) != 4 {
		return "", fmt.Errorf("simple CAPTCHA question was not parseable")
	}
	left, _ := strconv.Atoi(question[1])
	right, _ := strconv.Atoi(question[3])
	switch question[2] {
	case "+":
		return strconv.Itoa(left + right), nil
	case "-":
		return strconv.Itoa(left - right), nil
	case "×", "x", "*":
		return strconv.Itoa(left * right), nil
	default:
		return "", fmt.Errorf("unsupported simple CAPTCHA operation %q", question[2])
	}
}

func TestTier2NoJavaScriptPreferencesSyncImport(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	var markup, pageURL string
	err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			value := url.QueryEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1795700000}`)
			return network.SetCookie("cookie_consent", value).WithURL(baseURL(t)).Do(ctx)
		}),
		chromedp.Navigate(baseURL(t)+"/server/preferences/sync"),
		chromedp.OuterHTML("html", &markup),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`id="sync-url"`, `id="sync-code"`, `name="code"`, `class="stack" method="post" action="/server/preferences/sync"`} {
		if !strings.Contains(markup, expected) {
			t.Fatalf("no-JS sync page missing %q: %s", expected, markup)
		}
	}
	if err := chromedp.Run(ctx,
		chromedp.SetValue("#code", "theme=light"),
		chromedp.Click(`form[action="/server/preferences/sync"] button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Location(&pageURL),
		chromedp.Navigate(baseURL(t)+"/server/preferences"),
		chromedp.OuterHTML("html", &markup),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(pageURL, "/server/preferences/sync") || !strings.Contains(markup, `<option value="light" selected="">`) {
		t.Fatalf("no-JS preference import did not apply and return to the sync page: location=%q page=%s", pageURL, markup)
	}
}

func TestTier2NoJavaScriptPreferencesResetPopover(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	var markup string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			value := url.QueryEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1795700000}`)
			return network.SetCookie("cookie_consent", value).WithURL(baseURL(t)).Do(ctx)
		}),
		chromedp.Navigate(baseURL(t)+"/server/preferences"),
		chromedp.OuterHTML("html", &markup),
	); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`popovertarget="reset-preferences"`, `id="reset-preferences" popover`, "Forget me? This erases all site data except your sign-in for this site. It cannot be undone.", `name="action" value="reset"`} {
		if !strings.Contains(markup, expected) {
			t.Fatalf("preferences reset markup is missing %q: %s", expected, markup)
		}
	}
	if strings.Count(markup, `type="submit"`) != 2 || !strings.Contains(markup, `href="/"`) || !strings.Contains(markup, `popovertargetaction="hide"`) {
		t.Fatalf("preferences form does not expose only Save, Cancel, Reset, and the popover confirmation/dismiss controls: %s", markup)
	}
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			root, err := dom.GetDocument().Do(ctx)
			if err != nil {
				return err
			}
			button, err := dom.QuerySelector(root.NodeID, `button[popovertarget="reset-preferences"]`).Do(ctx)
			if err != nil {
				return err
			}
			if button == cdp.NodeID(0) {
				return fmt.Errorf("reset trigger button was not found")
			}
			if err := dom.ScrollIntoViewIfNeeded().WithNodeID(button).Do(ctx); err != nil {
				return err
			}
			box, err := dom.GetBoxModel().WithNodeID(button).Do(ctx)
			if err != nil {
				return err
			}
			if len(box.Content) < 8 {
				return fmt.Errorf("reset trigger has no clickable box")
			}
			x := (box.Content[0] + box.Content[2] + box.Content[4] + box.Content[6]) / 4
			y := (box.Content[1] + box.Content[3] + box.Content[5] + box.Content[7]) / 4
			if err := input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithClickCount(1).Do(ctx); err != nil {
				return err
			}
			if err := input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithClickCount(1).Do(ctx); err != nil {
				return err
			}
			popover, err := dom.QuerySelector(root.NodeID, "#reset-preferences").Do(ctx)
			if err != nil {
				return err
			}
			if err := css.Enable().Do(ctx); err != nil {
				return err
			}
			styles, _, err := css.GetComputedStyleForNode(popover).Do(ctx)
			if err != nil {
				return err
			}
			for _, style := range styles {
				if style.Name == "display" && style.Value == "block" {
					return nil
				}
			}
			return fmt.Errorf("reset popover remained closed after native click")
		}),
	); err != nil {
		t.Fatal(err)
	}
}

func TestTier2OwnerTokenFormAndCSRF(t *testing.T) {
	ctx, cancel := newBrowser(t, true)
	defer cancel()
	response, err := http.PostForm(baseURL(t)+"/server/preferences/token/create", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("form without CSRF token status=%d, want 403", response.StatusCode)
	}
	var html, pageURL string
	var createStatus int64
	chromedp.ListenTarget(ctx, func(event interface{}) {
		if response, ok := event.(*network.EventResponseReceived); ok && strings.HasSuffix(response.Response.URL, "/server/preferences/token/create") {
			createStatus = response.Response.Status
		}
	})
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/"),
		chromedp.Click(`#cookie-consent button[value="accept"]`),
		chromedp.WaitNotPresent(`#cookie-consent`),
		chromedp.Navigate(baseURL(t)+"/server/preferences/tokens"),
		chromedp.OuterHTML("html", &html),
		chromedp.Click(`form[action="/server/preferences/token/create"] button[type="submit"]`),
		chromedp.WaitVisible(".copy-value"),
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("token create browser flow failed (POST status %d): %v", createStatus, err)
	}
	if !strings.Contains(html, "Primary token") || !strings.Contains(html, "own_") {
		t.Fatalf("native no-JS token form did not issue and reveal the primary token; location=%q create_status=%d page=%s", pageURL, createStatus, html)
	}
	tokenMatch := regexp.MustCompile(`own_[A-Za-z0-9]{32}`).FindString(html)
	if tokenMatch == "" {
		t.Fatal("new primary token was not visible on the one-time issuance page")
	}
	var masked string
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL(t)+"/server/preferences/tokens"), chromedp.OuterHTML("html", &masked)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(masked, tokenMatch) || !strings.Contains(masked, "••") {
		t.Fatal("primary token was not masked after the one-time reveal")
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`form[action="/server/preferences/token/reveal"] button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, tokenMatch) {
		t.Fatal("reveal form did not show the primary token")
	}
	if !strings.Contains(masked, `action="/server/preferences/token/forget"`) {
		t.Fatal("owner token page omitted its forget form")
	}
	var cookies []*network.Cookie
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = storage.GetCookies().Do(ctx)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	ownerCookieFound := false
	for _, cookie := range cookies {
		if strings.Contains(cookie.Name, "owner_token") && cookie.Value != "" {
			ownerCookieFound = cookie.HTTPOnly
		}
	}
	if !ownerCookieFound {
		t.Fatal("primary owner token was not stored in an HttpOnly cookie")
	}
}

func TestTier2PrivacyConsentModal(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	var modalOpen, isModal, analyticsConsent bool
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/privacy"),
		chromedp.Click(`[data-action="cookie-preferences"]`),
		chromedp.Evaluate(`document.getElementById("cookie-preferences-modal").open`, &modalOpen),
		chromedp.Evaluate(`document.getElementById("cookie-preferences-modal").matches(":modal")`, &isModal),
		chromedp.Click(`#cookie-preferences input[name="consent_analytics"]`),
		chromedp.Click(`#cookie-preferences button.btn-primary[type="submit"]`),
		chromedp.WaitNotPresent(`#cookie-consent`),
	)
	if err != nil {
		t.Fatalf("privacy consent modal flow failed: %v", err)
	}
	if !modalOpen || !isModal {
		t.Fatalf("manage preferences did not open a native modal: open=%v modal=%v", modalOpen, isModal)
	}
	var cookies []*network.Cookie
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = storage.GetCookies().Do(ctx)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	for _, cookie := range cookies {
		if cookie.Name != "cookie_consent" {
			continue
		}
		value, err := url.QueryUnescape(cookie.Value)
		if err != nil {
			t.Fatalf("decode consent cookie from browser cookie jar: %v", err)
		}
		var consent struct {
			Analytics bool `json:"analytics"`
		}
		if err := json.Unmarshal([]byte(value), &consent); err != nil {
			t.Fatalf("decode consent state from browser cookie jar: %v", err)
		}
		analyticsConsent = consent.Analytics
		break
	}
	if !analyticsConsent {
		t.Fatal("saving modal consent did not persist the analytics choice")
	}
}

func TestTier3BrowserResponsiveAssetsAndTheme(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	var consoleErrors []string
	var failedRequests []string
	chromedp.ListenTarget(ctx, func(event interface{}) {
		switch value := event.(type) {
		case *network.EventLoadingFailed:
			failedRequests = append(failedRequests, value.ErrorText)
		case *runtime.EventConsoleAPICalled:
			if value.Type == "error" {
				for _, argument := range value.Args {
					consoleErrors = append(consoleErrors, fmt.Sprint(argument.Value))
				}
			}
		}
	})
	if err := chromedp.Run(ctx, network.Enable(), runtime.Enable()); err != nil {
		t.Fatal(err)
	}
	var dimensions struct {
		ScrollWidth int `json:"scrollWidth"`
		ClientWidth int `json:"clientWidth"`
	}
	var theme string
	var preferenceConsent string
	var consentCookies string
	var currentURL string
	var firstBackground, secondBackground string
	var themeClasses [4]string
	var navigationOpen bool
	var consentStatus int64
	chromedp.ListenTarget(ctx, func(event interface{}) {
		if response, ok := event.(*network.EventResponseReceived); ok && strings.HasSuffix(response.Response.URL, "/server/consent") {
			consentStatus = response.Response.Status
		}
	})
	err := chromedp.Run(ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(baseURL(t)+"/search?q=90210"),
		chromedp.Click(`#cookie-consent button[value="accept"]`),
		chromedp.WaitNotPresent(`#cookie-consent`),
		chromedp.Navigate(baseURL(t)+"/search?q=90210"),
		chromedp.Evaluate(`document.documentElement.dataset.preferenceConsent`, &preferenceConsent),
		chromedp.Evaluate(`document.cookie`, &consentCookies),
		chromedp.Location(&currentURL),
		chromedp.Evaluate(`({scrollWidth: document.documentElement.scrollWidth, clientWidth: document.documentElement.clientWidth})`, &dimensions),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &theme),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &firstBackground),
		chromedp.Evaluate(`document.documentElement.className`, &themeClasses[0]),
		chromedp.Click(`.theme-toggle-form button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &secondBackground),
		chromedp.Evaluate(`document.documentElement.className`, &themeClasses[1]),
		chromedp.Click(`.theme-toggle-form button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`document.documentElement.className`, &themeClasses[2]),
		chromedp.Click(`.theme-toggle-form button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`document.documentElement.className`, &themeClasses[3]),
		chromedp.Click(".nav-toggle"),
		chromedp.Evaluate(`document.querySelector("#nav-toggle").checked`, &navigationOpen),
	)
	if err != nil {
		t.Fatalf("responsive browser flow failed (consent POST status %d): %v", consentStatus, err)
	}
	if preferenceConsent != "true" {
		t.Fatalf("browser did not persist accepted preference-cookie consent: value=%q cookies=%q URL=%q", preferenceConsent, consentCookies, currentURL)
	}
	if dimensions.ScrollWidth > dimensions.ClientWidth {
		t.Errorf("mobile page has horizontal overflow: scroll=%d client=%d", dimensions.ScrollWidth, dimensions.ClientWidth)
	}
	if theme == "" {
		t.Error("body computed style is empty")
	}
	if firstBackground == secondBackground {
		t.Errorf("theme submit did not change computed background: first=%q second=%q classes=%v", firstBackground, secondBackground, themeClasses)
	}
	for _, requiredTheme := range []string{"theme-light", "theme-auto", "theme-dark"} {
		found := false
		for _, className := range themeClasses {
			if strings.Contains(className, requiredTheme) {
				found = true
			}
		}
		if !found {
			t.Errorf("theme switch sequence did not render %s", requiredTheme)
		}
	}
	if !navigationOpen {
		t.Error("mobile navigation toggle did not open the navigation drawer")
	}
	if len(failedRequests) != 0 {
		t.Errorf("failed browser requests: %v", failedRequests)
	}
	if len(consoleErrors) != 0 {
		t.Errorf("browser console errors: %v", consoleErrors)
	}
}

func TestTier3BrowserWellKnownEntryPreview(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	var consoleErrors, failedRequests []string
	chromedp.ListenTarget(ctx, func(event interface{}) {
		switch value := event.(type) {
		case *network.EventLoadingFailed:
			failedRequests = append(failedRequests, value.ErrorText)
		case *runtime.EventConsoleAPICalled:
			if value.Type == "error" {
				for _, argument := range value.Args {
					consoleErrors = append(consoleErrors, fmt.Sprint(argument.Value))
				}
			}
		}
	})
	if err := chromedp.Run(ctx, network.Enable(), runtime.Enable()); err != nil {
		t.Fatal(err)
	}
	var pageURL, html string
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/well-known"),
		chromedp.WaitVisible("#well-known-entry", chromedp.ByID),
		chromedp.SetValue("#well-known-entry", "llms", chromedp.ByID),
		chromedp.Click(`section[aria-labelledby="well-known-preview"] button[type="submit"]`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &html),
	)
	if err != nil {
		t.Fatalf("browser well-known selection and preview failed: %v", err)
	}
	if !strings.Contains(pageURL, "entry=llms") || !strings.Contains(html, `option value="llms" selected`) {
		t.Fatalf("browser selection did not preserve the chosen entry: URL=%q", pageURL)
	}
	if !strings.Contains(html, `<pre class="code-block">`) || strings.Contains(html, `name="token"`) {
		t.Fatal("browser well-known selection did not render its body preview without a challenge token field")
	}
	wellKnownPreviewMatchesServedBody(t, html)
	if len(failedRequests) != 0 {
		t.Errorf("well-known page browser requests failed: %v", failedRequests)
	}
	if len(consoleErrors) != 0 {
		t.Errorf("well-known page console errors: %v", consoleErrors)
	}
}

func TestTier3OfflinePageVariantsAndSynthesizedFallback(t *testing.T) {
	ctx, cancel := newBrowser(t, false)
	defer cancel()
	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		t.Fatal(err)
	}
	var onlineStrings struct {
		Lang        string `json:"lang"`
		Location    string `json:"location"`
		TitleText   string `json:"titleText"`
		BodyText    string `json:"bodyText"`
		OfflineMeta string `json:"offlineMeta"`
		Dir         string `json:"dir"`
		Title       string `json:"title"`
		Heading     string `json:"heading"`
		Message     string `json:"message"`
		Reload      string `json:"reload"`
		Variant     string `json:"variant"`
		Page        bool   `json:"page"`
		PageKey     string `json:"pageKey"`
		PageHeading string `json:"pageHeading"`
		Strings     bool   `json:"strings"`
	}
	readOfflineCache := `(async () => {
	  const variant = document.querySelector('meta[name="offline-variant"]')?.content || '';
	  let cacheName = '';
	  let cache = null;
	  let pageKey = '';
	  for (let attempt = 0; attempt < 50 && !pageKey; attempt++) {
	    cacheName = (await caches.keys()).find(key => key.startsWith('zipcodes-cache-')) || '';
	    cache = cacheName ? await caches.open(cacheName) : null;
	    const pageKeys = cache ? await cache.keys() : [];
	    pageKey = pageKeys.map(key => {
	      const path = new URL(key.url).pathname;
	      return path === '/__offline/' + variant + '/server/about' ? path : '';
	    }).find(Boolean) || '';
	    if (!pageKey) await new Promise(resolve => setTimeout(resolve, 100));
	  }
	  const strings = await (await caches.open('zipcodes-offline-strings')).match('/offline-strings.json');
	  const text = strings ? await strings.json() : {};
	  return {
			lang: text.lang || '', location: location.href, titleText: document.title,
			bodyText: document.body?.innerText?.slice(0, 300) || '',
			offlineMeta: document.querySelector('meta[name="offline-variant"]')?.outerHTML || '',
			dir: text.dir || '', title: text.title || '', heading: text.heading || '',
	    message: text.message || '', reload: text.reload || '', variant,
	    page: Boolean(pageKey), pageKey, pageHeading: document.querySelector('main h1')?.textContent || '',
	    strings: Boolean(strings)
	  };
	})()`
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/about"),
		chromedp.Sleep(time.Second),
		chromedp.Evaluate(readOfflineCache, &onlineStrings, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	)
	if err != nil {
		t.Fatalf("online offline-cache setup failed: %v", err)
	}
	if onlineStrings.Variant == "" || !onlineStrings.Page || onlineStrings.PageKey != "/__offline/"+onlineStrings.Variant+"/server/about" || onlineStrings.PageHeading == "" || !onlineStrings.Strings || onlineStrings.Lang == "" || onlineStrings.Title == "" || onlineStrings.Heading == "" || onlineStrings.Message == "" || onlineStrings.Reload == "" {
		t.Fatalf("online page did not save its variant, public copy, and translated fallback strings: %+v", onlineStrings)
	}
	if err := chromedp.Run(ctx,
		network.SetCacheDisabled(true),
		network.SetBlockedURLs().WithURLPatterns([]*network.BlockPattern{{URLPattern: baseURL(t) + "/server/about*"}}),
		network.OverrideNetworkState(true, 0, -1, -1),
		chromedp.Evaluate(`new Promise((resolve, reject) => {
		  const worker = navigator.serviceWorker.controller;
		  if (!worker) return reject(new Error('service worker is not controlling the page'));
		  const channel = new MessageChannel();
		  channel.port1.onmessage = () => resolve(true);
		  worker.postMessage({ type: 'NETWORK_STATUS', online: navigator.onLine }, [channel.port2]);
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.Navigate(baseURL(t)+"/server/about"),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('main h1')?.textContent || ''`, &onlineStrings.PageHeading),
	); err != nil {
		t.Fatalf("same-variant offline navigation failed: %v", err)
	}
	if onlineStrings.PageHeading == "" || onlineStrings.PageHeading == onlineStrings.Heading {
		t.Fatalf("offline navigation did not serve the cached page variant: heading=%q fallback=%q", onlineStrings.PageHeading, onlineStrings.Heading)
	}
	var alternateVariant string
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`(async () => {
		  const cacheName = (await caches.keys()).find(key => key.startsWith('zipcodes-cache-'));
		  const cache = cacheName ? await caches.open(cacheName) : null;
		  const current = cache ? await cache.match('/__offline/current-variant') : null;
		  const variant = current ? await current.text() : '';
		  const parts = variant.split('.');
		  if (parts.length !== 3) throw new Error('current offline variant is malformed');
		  const alternate = (parts[0] === 'dark' ? 'light' : 'dark') + '.' + parts[1] + '.' + parts[2];
		  const worker = navigator.serviceWorker.controller;
		  if (!worker) throw new Error('service worker is not controlling the page');
		  worker.postMessage({ type: 'OFFLINE_VARIANT', variant: alternate });
		  for (let attempt = 0; attempt < 40; attempt++) {
		    const stored = cache ? await cache.match('/__offline/current-variant') : null;
		    if (stored && await stored.text() === alternate) return alternate;
		    await new Promise(resolve => setTimeout(resolve, 25));
		  }
		  throw new Error('alternate variant was not persisted');
			})()`, &alternateVariant, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	); err != nil {
		t.Fatalf("could not select an uncached offline variant: %v", err)
	}
	resumeServer := pauseE2EServer(t)
	navigationErr := chromedp.Run(ctx,
		chromedp.Navigate(baseURL(t)+"/server/about?lang=en"),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('main h1')?.textContent || ''`, &onlineStrings.PageHeading),
	)
	resumeServer()
	if navigationErr != nil {
		t.Fatalf("alternate-variant offline navigation failed: %v", navigationErr)
	}
	if onlineStrings.PageHeading != onlineStrings.Heading {
		var state struct {
			Location   string `json:"location"`
			Online     bool   `json:"online"`
			Controlled bool   `json:"controlled"`
			Variant    string `json:"variant"`
		}
		_ = chromedp.Run(ctx, chromedp.Evaluate(`(async () => {
			const cacheName = (await caches.keys()).find(key => key.startsWith('zipcodes-cache-')) || '';
			const cache = cacheName ? await caches.open(cacheName) : null;
			const stored = cache ? await cache.match('/__offline/current-variant') : null;
			return {
				location: location.href,
				online: navigator.onLine,
				controlled: Boolean(navigator.serviceWorker.controller),
				variant: stored ? await stored.text() : ''
			};
		})()`, &state, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}))
		t.Fatalf("uncached offline variant served another variant instead of fallback: heading=%q fallback=%q variant=%q state=%+v", onlineStrings.PageHeading, onlineStrings.Heading, alternateVariant, state)
	}
	if err := chromedp.Run(ctx,
		network.SetBlockedURLs().WithURLPatterns([]*network.BlockPattern{}),
		network.OverrideNetworkState(false, 0, -1, -1),
		chromedp.ActionFunc(func(ctx context.Context) error {
			return network.SetCookie("zipcodes_visitor_flash", "flash:success:web.toast.preferences_saved").WithURL(baseURL(t)).Do(ctx)
		}),
		chromedp.Navigate(baseURL(t)+"/server/about"),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate(readOfflineCache, &onlineStrings, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	); err != nil {
		t.Fatalf("private-response cache cleanup failed: %v", err)
	}
	if onlineStrings.Page {
		t.Fatalf("page that became visitor-specific retained an offline copy: %+v", onlineStrings)
	}
	if err := chromedp.Run(ctx, network.OverrideNetworkState(true, 0, -1, -1)); err != nil {
		t.Fatal(err)
	}
	var fallback struct {
		Lang    string `json:"lang"`
		Dir     string `json:"dir"`
		Title   string `json:"title"`
		Heading string `json:"heading"`
		Message string `json:"message"`
	}
	resumeServerAgain := pauseE2EServer(t)
	navigationErr = chromedp.Run(ctx,
		chromedp.Evaluate(`new Promise((resolve, reject) => {
		  const worker = navigator.serviceWorker.controller;
		  if (!worker) return reject(new Error('service worker is not controlling the page'));
	  const channel = new MessageChannel();
		  channel.port1.onmessage = () => resolve(true);
		  worker.postMessage({ type: 'NETWORK_STATUS', online: navigator.onLine }, [channel.port2]);
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.Navigate(baseURL(t)+"/server/privacy"),
		chromedp.Evaluate(`({lang: document.documentElement.lang, dir: document.documentElement.dir, title: document.title, heading: document.querySelector('main h1')?.textContent || '', message: document.querySelector('main p')?.textContent || ''})`, &fallback),
	)
	resumeServerAgain()
	if navigationErr != nil {
		t.Fatalf("offline fallback navigation failed: %v", navigationErr)
	}
	if fallback.Lang != onlineStrings.Lang || fallback.Dir != onlineStrings.Dir || fallback.Title != onlineStrings.Title || fallback.Heading != onlineStrings.Heading || fallback.Message != onlineStrings.Message {
		t.Fatalf("synthesized offline page did not use the saved localized strings: got %+v, want language=%q direction=%q title=%q heading=%q message=%q", fallback, onlineStrings.Lang, onlineStrings.Dir, onlineStrings.Title, onlineStrings.Heading, onlineStrings.Message)
	}
}
