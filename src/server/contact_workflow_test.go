package server

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestContactSecurityIDRotatesWithPreviousWindowGrace(t *testing.T) {
	now := time.Unix(350000, 0)
	workflow := &ContactWorkflow{InstallationSecret: []byte("01234567890123456789012345678901")}
	current := workflow.SecurityID(now)
	if _, ok := workflow.ValidSecurityID(current, now); !ok {
		t.Fatal("current security ID was rejected")
	}
	previous := workflow.securityID(now.Unix()/172800 - 1)
	if _, ok := workflow.ValidSecurityID(previous, now); !ok {
		t.Fatal("previous security ID was rejected during grace window")
	}
	if _, ok := workflow.ValidSecurityID("invalid", now); ok {
		t.Fatal("invalid security ID was accepted")
	}
}

func TestContactFormTokenSingleUseAndMinimumAge(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	workflow := &ContactWorkflow{InstallationSecret: []byte("01234567890123456789012345678901"), Now: func() time.Time { return now }, MinFill: 3 * time.Second, MaxAge: time.Hour}
	workflow.defaults()
	token, err := workflow.formToken(now)
	if err != nil {
		t.Fatal(err)
	}
	if workflow.validFormToken(token, now, true) {
		t.Fatal("too-young form token was accepted")
	}
	now = now.Add(3 * time.Second)
	if !workflow.validFormToken(token, now, true) {
		t.Fatal("valid form token was rejected")
	}
	if workflow.validFormToken(token, now, true) {
		t.Fatal("replayed form token was accepted")
	}
}

func TestContactReviewHashDoesNotRequireRepeatingCaptcha(t *testing.T) {
	workflow := &ContactWorkflow{}
	first := contactPayload{"name": "A", "email": "a@example.test", "message": "Report", "captcha_id": "id1", "captcha_answer": "42", "csrf_token": "first"}
	confirm := contactPayload{"name": "A", "email": "a@example.test", "message": "Report", "step": "confirm", "confirmed": "true"}
	if workflow.fieldsHash(first) != workflow.fieldsHash(confirm) {
		t.Fatal("review hash changed when CAPTCHA proof was correctly omitted")
	}
	confirm["message"] = "Changed"
	if workflow.fieldsHash(first) == workflow.fieldsHash(confirm) {
		t.Fatal("review hash did not change after message edit")
	}
}

func TestContactCSRFIsAcceptedAsWorkflowControl(t *testing.T) {
	workflow := &ContactWorkflow{}
	fields := contactPayload{"name": "Reporter", "email": "reporter@example.test", "type": "privacy", "request_kind": "access", "subject": "Request", "message": "Please help", "csrf_token": "signed-token"}
	if err := workflow.validateShape(fields, false); err != nil {
		t.Fatalf("CSRF token rejected as workflow control: %v", err)
	}
	if got := contactMaxLength("csrf_token"); got != 128 {
		t.Fatalf("CSRF token max length = %d, want 128", got)
	}
}

func TestContactBlockReasonDistinguishesMarkup(t *testing.T) {
	if got := contactContentBlockReason(fmt.Errorf("markup")); got != "markup" {
		t.Fatalf("markup block reason = %q", got)
	}
	if got := contactContentBlockReason(fmt.Errorf("external link")); got != "content" {
		t.Fatalf("content block reason = %q", got)
	}
}

func TestContactAllowedLinkHostStripsRequestPort(t *testing.T) {
	workflow := &ContactWorkflow{}
	request := httptest.NewRequest(http.MethodPost, "http://zipcodes.example.test:64731/server/contact", nil)
	if !workflow.allowedLinkHost(request, "zipcodes.example.test") {
		t.Fatal("request hostname with a port was not accepted for its reported URL")
	}
	if workflow.allowedLinkHost(request, "other.example.test") {
		t.Fatal("unrelated reported URL hostname was accepted")
	}
}

func TestContactAPIRejectsBrowserCSRFField(t *testing.T) {
	workflow := &ContactWorkflow{}
	workflow.defaults()
	request := httptest.NewRequest("POST", "/api/v1/server/contact", nil)
	response := httptest.NewRecorder()
	workflow.serveAPI(response, request, contactPayload{"csrf_token": "browser-token"})
	if response.Code != 400 {
		t.Fatalf("API request with csrf_token status = %d, want 400", response.Code)
	}
}

func TestContactRateLimitAndDuplicateWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	workflow := &ContactWorkflow{Now: func() time.Time { return now }, PerIP: 5, PerEmail: 20, Global: 20, Window: time.Hour, DuplicateWindow: time.Hour}
	workflow.defaults()
	request := httptest.NewRequest("POST", "/server/contact", nil)
	request.RemoteAddr = "192.0.2.4:1234"
	for i := 0; i < 5; i++ {
		if reason := workflow.rateExceeded(request, "a@example.test", true); reason != "" {
			t.Fatalf("submission %d was rate limited: %s", i+1, reason)
		}
	}
	if reason := workflow.rateExceeded(request, "a@example.test", false); reason != "rate_ip" {
		t.Fatalf("sixth submission reason = %q, want rate_ip", reason)
	}
	fields := contactPayload{"email": "a@example.test", "subject": "Question", "message": "A report"}
	if workflow.duplicate(fields) || !workflow.duplicate(fields) {
		t.Fatal("duplicate suppression did not accept first and suppress second submission")
	}
}

func TestContactOriginRequiresMatchingOrigin(t *testing.T) {
	request := httptest.NewRequest("POST", "https://zipcodes.example.test/server/contact", nil)
	request.Host = "zipcodes.example.test"
	if contactSameOrigin(request) {
		t.Fatal("request without origin metadata was accepted")
	}
	request.Header.Set("Origin", "https://zipcodes.example.test")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if !contactSameOrigin(request) {
		t.Fatal("matching same-origin request was rejected")
	}
	request.Header.Set("Origin", "https://attacker.example")
	if contactSameOrigin(request) {
		t.Fatal("cross-origin request was accepted")
	}
}

func TestContactTemplateFailureUsesSelectedLanguage(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeContactTemplateFailure(w, r, http.StatusInternalServerError)
	})).ServeHTTP(response, request)
	want := i18n.T("es", "errors.service_unavailable", nil)
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("Spanish contact template failure = %d %q, want %q", response.Code, response.Body.String(), want)
	}
}

func TestContactShapeUsesTypeSpecificFieldSets(t *testing.T) {
	workflow := &ContactWorkflow{}
	base := contactPayload{"name": "Reporter", "email": "reporter@example.test", "type": "privacy", "request_kind": "access", "subject": "Request", "message": "Please help"}
	if err := workflow.validateShape(base, false); err != nil {
		t.Fatalf("valid privacy fields rejected: %v", err)
	}
	base["reported_url"] = "https://zipcodes.example.test/"
	if err := workflow.validateShape(base, false); err == nil {
		t.Fatal("privacy form accepted a field belonging to another type")
	}
	security := contactPayload{"name": "Reporter", "email": "reporter@example.test", "security_id": "0123456789abcdef", "component": "API", "severity": "high", "summary": "Issue", "steps": "Reproduce", "impact": "Impact", "credit_preference": "no", "coordinated_disclosure": "true"}
	if err := workflow.validateShape(security, true); err != nil {
		t.Fatalf("valid security fields rejected: %v", err)
	}
	security["type"] = "security"
	if err := workflow.validateShape(security, true); err == nil {
		t.Fatal("security form accepted a Type field")
	}
}

func TestContactShapeErrorsIdentifyInvalidField(t *testing.T) {
	workflow := &ContactWorkflow{}
	fields := contactPayload{"name": "Reporter", "email": "reporter@example.test", "type": "privacy", "request_kind": "access", "subject": "Request", "message": "Please help"}
	fields["email"] = "not-an-email"
	err := workflow.validateShape(fields, false)
	if got := contactFieldName(err); got != "email" {
		t.Fatalf("contact field error = %q, want email", got)
	}
}

func TestContactCaptchaDescriptorUsesDocumentedFieldNames(t *testing.T) {
	workflow := &ContactWorkflow{}
	request := httptest.NewRequest("GET", "/api/v1/server/contact", nil)
	descriptor := workflow.captchaDescriptor(request, "challenge-id", "What is 3 + 4?")
	if descriptor["captcha_id"] != "challenge-id" || descriptor["question"] != "What is 3 + 4?" {
		t.Fatalf("simple captcha descriptor = %#v", descriptor)
	}
	if _, ok := descriptor["id"]; ok {
		t.Fatalf("simple captcha descriptor uses undocumented id key: %#v", descriptor)
	}
}

func TestProviderCaptchaExposesNoJavaScriptFallback(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/contact", nil)
	for _, provider := range []string{"recaptcha", "hcaptcha"} {
		workflow := &ContactWorkflow{CaptchaProvider: provider, CaptchaSiteKey: "site-key"}
		descriptor := workflow.captchaDescriptor(request, "fallback-id", "What is 5 + 3?")
		fallback, ok := descriptor["fallback"].(map[string]string)
		if !ok || fallback["provider"] != "simple" || fallback["captcha_id"] != "fallback-id" || fallback["question"] != "What is 5 + 3?" {
			t.Errorf("%s CAPTCHA fallback descriptor = %#v", provider, descriptor["fallback"])
		}
		markup, err := renderPageTemplate(request, "template/page/contact.tmpl", "content", contactPageTemplateData{
			Lang:    "en",
			Captcha: contactCaptchaTemplateData{Lang: "en", Provider: provider, ID: "fallback-id", Question: "What is 5 + 3?", SiteKey: "site-key"},
		})
		if err != nil {
			t.Fatalf("render %s CAPTCHA fallback: %v", provider, err)
		}
		for _, expected := range []string{"<noscript>", `name="captcha_id" value="fallback-id"`, `name="captcha_answer"`, "What is 5 + 3?"} {
			if !strings.Contains(html.UnescapeString(string(markup)), expected) {
				t.Errorf("%s CAPTCHA markup omitted %q: %s", provider, expected, markup)
			}
		}
	}
}

func TestProviderCaptchaRendersDirectFallbackForTextBrowsers(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	request.Header.Set("User-Agent", "Lynx/2.9")
	markup, err := renderPageTemplate(request, "template/page/contact.tmpl", "content", contactPageTemplateData{
		Lang:    "en",
		Captcha: contactCaptchaTemplateData{Lang: "en", Provider: "recaptcha", ID: "fallback-id", Question: "What is 5 + 3?", SiteKey: "site-key", NoJS: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`name="captcha_id" value="fallback-id"`, `name="captcha_answer"`, "What is 5 + 3?"} {
		if !strings.Contains(html.UnescapeString(string(markup)), expected) {
			t.Errorf("no-JavaScript CAPTCHA markup omitted %q: %s", expected, markup)
		}
	}
	for _, forbidden := range []string{"<script", "<noscript>", "g-recaptcha", "data-sitekey="} {
		if strings.Contains(string(markup), forbidden) {
			t.Errorf("no-JavaScript CAPTCHA markup contains %q: %s", forbidden, markup)
		}
	}
}

func TestSecurityReportComponentLogValueIsSanitized(t *testing.T) {
	if got := sanitizeSecurityComponent(" API\n\tendpoint\x00 "); got != "API endpoint" {
		t.Fatalf("sanitized component = %q, want %q", got, "API endpoint")
	}
}

func TestContactHTMLRetryIncludesFreshTokenAndCaptcha(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	workflow := &ContactWorkflow{
		InstallationSecret: []byte("01234567890123456789012345678901"),
		Now:                func() time.Time { return now },
		IssueCaptcha: func(context.Context, *http.Request) (string, string, error) {
			return "fresh-captcha", "What is 2 + 2?", nil
		},
	}
	oldToken, err := workflow.formToken(now.Add(-10 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/server/contact", nil)
	response := httptest.NewRecorder()
	workflow.renderContactRetryError(response, request, http.StatusBadRequest, "VALIDATION_FAILED", "Your message could not be sent.", "captcha", contactPayload{"type": "privacy", "name": "Report", "email": "report@example.test", "request_kind": "access", "subject": "Subject", "message": "Details", "form_token": oldToken}, false)
	body := response.Body.String()
	if response.Code != http.StatusBadRequest || !strings.Contains(body, `name="captcha_id" value="fresh-captcha"`) || !strings.Contains(html.UnescapeString(body), "What is 2 + 2?") {
		t.Fatalf("retry page missing fresh challenge: status=%d body=%s", response.Code, body)
	}
	if strings.Contains(body, oldToken) || !strings.Contains(body, `name="message" value="Details"`) {
		t.Fatalf("retry page did not replace the form token or preserve the submission: %s", body)
	}
}

func TestContactTypeFieldsUseRequestLanguage(t *testing.T) {
	workflow := &ContactWorkflow{}
	for _, test := range []struct {
		typ  string
		want []string
	}{{"abuse", []string{"URL denunciada", "Motivo", "Contenido ilegal"}}, {"dmca", []string{"Obra protegida por derechos de autor", "Creo de buena fe"}}, {"privacy", []string{"Tipo de solicitud", "Acceso"}}, {"security", []string{"Componente afectado", "Gravedad", "Crítica"}}} {
		t.Run(test.typ, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/contact?lang=es", nil)
			var markup string
			handler := i18n.LanguageContextMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
				lang := i18n.FromContext(request.Context())
				fields, err := renderPageTemplate(request, "template/page/contact.tmpl", "content", contactPageTemplateData{
					Lang:   lang,
					Fields: contactTemplateFields{Lang: lang, Fields: workflow.pageFormFields(lang, test.typ, test.typ == "security", request)},
				})
				if err != nil {
					t.Errorf("render %s contact fields: %v", test.typ, err)
					return
				}
				markup = string(fields)
			}))
			handler.ServeHTTP(httptest.NewRecorder(), request)
			for _, expected := range test.want {
				if !strings.Contains(markup, expected) {
					t.Errorf("%s form did not translate %q: %s", test.typ, expected, markup)
				}
			}
		})
	}
}

func TestContactEditFieldOrderPreservesEachTypeOrder(t *testing.T) {
	for _, test := range []struct {
		typ  string
		want []string
	}{{"abuse", []string{"name", "email", "reported_url", "reason", "subject", "message"}}, {"dmca", []string{"name", "email", "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature", "subject", "message"}}, {"privacy", []string{"name", "email", "request_kind", "subject", "message"}}} {
		if got := contactEditFieldOrder(contactPayload{"type": test.typ}, false); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s edit field order = %v, want %v", test.typ, got, test.want)
		}
	}
	security := []string{"name", "email", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure"}
	if got := contactEditFieldOrder(nil, true); !reflect.DeepEqual(got, security) {
		t.Errorf("security edit field order = %v, want %v", got, security)
	}
}

func TestContactAPIConditionalFieldsMatchTypeRules(t *testing.T) {
	for _, test := range []struct {
		typ      string
		name     string
		wantRule map[string]any
	}{{"abuse", "reported_url", map[string]any{"field": "type", "in": []string{"abuse", "dmca"}}}, {"abuse", "reason", map[string]any{"field": "type", "equals": "abuse"}}, {"dmca", "signature", map[string]any{"field": "type", "equals": "dmca"}}} {
		var found map[string]any
		for _, descriptor := range contactFieldDescriptors(test.typ, false) {
			if descriptor["name"] == test.name {
				found = descriptor
				break
			}
		}
		if found == nil || found["required"] != false {
			t.Fatalf("%s/%s conditional field descriptor = %#v", test.typ, test.name, found)
		}
		got, ok := found["required_when"].(map[string]any)
		if !ok || !reflect.DeepEqual(got, test.wantRule) {
			t.Fatalf("%s/%s required_when = %#v, want %#v", test.typ, test.name, found["required_when"], test.wantRule)
		}
	}
}

func TestContactAPIFormDescriptorIncludesEveryOfferedType(t *testing.T) {
	fields := contactFieldDescriptors("", false)
	want := map[string]bool{"type": false, "reported_url": false, "reason": false, "copyrighted_work": false, "good_faith": false, "accuracy": false, "signature": false, "request_kind": false, "captcha": false}
	for _, descriptor := range fields {
		if name, ok := descriptor["name"].(string); ok {
			if _, exists := want[name]; exists {
				want[name] = true
			}
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("API contact descriptor omits %q", name)
		}
	}
}
