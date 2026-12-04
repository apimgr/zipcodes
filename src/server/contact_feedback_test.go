package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestContactValidationAndRateErrorsRenderLocalizedFeedback(t *testing.T) {
	server, _ := newTestServer(t)
	for _, tc := range []struct {
		name   string
		status int
		kind   string
		text   string
	}{
		{name: "validation", status: http.StatusBadRequest, kind: "error", text: "Your message could not be sent."},
		{name: "rate limit", status: http.StatusTooManyRequests, kind: "warning", text: "Please try again later."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := &ContactWorkflow{
				InstallationSecret: []byte("01234567890123456789012345678901"),
				Now:                func() time.Time { return time.Unix(1_800_000_000, 0) },
				Window:             time.Minute,
				RenderPage: func(w http.ResponseWriter, r *http.Request, title, lead, body string) {
					server.writePublicPage(w, r, publicPage{Title: title, PageHeading: title, Lead: lead, Content: body})
				},
			}
			request := httptest.NewRequest(http.MethodPost, "/server/contact", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Accept-Language", "es")
			response := httptest.NewRecorder()
			handler := i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				workflow.contactErrorForField(w, r, tc.status, "VALIDATION_FAILED", tc.text, "captcha")
			}))
			handler.ServeHTTP(response, request)

			want := contactMessage("es", tc.text)
			body := response.Body.String()
			if response.Code != tc.status || !strings.Contains(body, `data-visitor-flash="`+tc.kind+`"`) || !strings.Contains(body, want) {
				t.Fatalf("contact error = %d, expected localized %s feedback %q: %s", response.Code, tc.kind, want, body)
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("contact error cache policy = %q, want no-store", response.Header().Get("Cache-Control"))
			}
		})
	}
}
