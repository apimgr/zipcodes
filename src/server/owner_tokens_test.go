package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestParseTokenExpiryUsesUTCDateEndAndExactDurations(t *testing.T) {
	now := time.Date(2026, time.December, 2, 1, 0, 0, 0, time.FixedZone("operator", -5*60*60))
	dateExpiry := time.Date(2026, time.December, 3, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  *time.Time
	}{
		{value: "never"},
		{value: ""},
		{value: "7d", want: timePointer(now.UTC().Add(7 * 24 * time.Hour))},
		{value: "30d", want: timePointer(now.UTC().Add(30 * 24 * time.Hour))},
		{value: "90d", want: timePointer(now.UTC().Add(90 * 24 * time.Hour))},
		{value: "1y", want: timePointer(now.UTC().Add(365 * 24 * time.Hour))},
		{value: "2026-12-02", want: &dateExpiry},
		{value: "2026-12-03", want: timePointer(time.Date(2026, time.December, 4, 0, 0, 0, 0, time.UTC))},
	} {
		t.Run(test.value, func(t *testing.T) {
			got, err := parseTokenExpiry(test.value, now)
			if err != nil {
				t.Fatalf("parseTokenExpiry(%q) error = %v", test.value, err)
			}
			if test.want == nil {
				if got != nil {
					t.Fatalf("parseTokenExpiry(%q) = %s, want no expiry", test.value, got)
				}
				return
			}
			if got == nil || !got.Equal(*test.want) || got.Location() != time.UTC {
				t.Fatalf("parseTokenExpiry(%q) = %v, want %s UTC", test.value, got, test.want.Format(time.RFC3339))
			}
		})
	}
	for _, invalid := range []string{"2026-12-01", "2026-02-30", "today"} {
		if got, err := parseTokenExpiry(invalid, now); err == nil || got != nil {
			t.Errorf("parseTokenExpiry(%q) = %v, %v; want an error and no expiry", invalid, got, err)
		}
	}
}

func timePointer(value time.Time) *time.Time {
	return &value
}

func TestOwnerTokenManagementRequiresPrimaryScope(t *testing.T) {
	server, _ := newTestServer(t)
	_, primary, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	create := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"read-only","scope":"read"}`))
	create.Header.Set("Authorization", "Bearer "+primary)
	create.Header.Set("Content-Type", "application/json")
	created := httptest.NewRecorder()
	server.Router().ServeHTTP(created, create)
	var response struct {
		Data struct {
			LinkedToken string `json:"linked_token"`
		} `json:"data"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &response) != nil || response.Data.LinkedToken == "" {
		t.Fatalf("linked token creation = %d %s", created.Code, created.Body.String())
	}

	for _, test := range []struct {
		name       string
		token      string
		wantStatus int
		challenge  string
	}{
		{name: "missing", wantStatus: http.StatusUnauthorized, challenge: `Bearer realm="zipcodes"`},
		{name: "linked scope", token: response.Data.LinkedToken, wantStatus: http.StatusForbidden, challenge: `Bearer error="insufficient_scope"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/tokens", nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			result := httptest.NewRecorder()
			server.Router().ServeHTTP(result, request)
			if result.Code != test.wantStatus || result.Header().Get("WWW-Authenticate") != test.challenge {
				t.Fatalf("token list auth = %d %q %s", result.Code, result.Header().Get("WWW-Authenticate"), result.Body.String())
			}
		})
	}
}

func TestOwnerTokenRevealRendersCredentialOnlyAsVisibleText(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: token})
	request.AddCookie(&http.Cookie{Name: tokenViewCookie, Value: server.signTokenViewCookie("primary")})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "<code>"+token+"</code>") {
		t.Fatalf("revealed token page status=%d body does not show the token visibly", response.Code)
	}
	if strings.Contains(body, "data-copy=\""+token+"\"") {
		t.Fatal("revealed token was copied into a data-copy attribute")
	}
}

func TestOwnerTokenPageHEADDoesNotTouchOrRefreshOwnerToken(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodHead, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: token})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.Len() != 0 || len(response.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("owner-token HEAD = %d body=%q cookies=%q", response.Code, response.Body.String(), response.Header().Values("Set-Cookie"))
	}
	stored, err := server.db.APITokenByHash(tokenHash(token))
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastUsedAt != nil {
		t.Fatalf("owner-token HEAD updated last_used_at: %s", stored.LastUsedAt)
	}
}

func TestOwnerTokenRestoreLeavesTokenAndOwnerUsageUnchanged(t *testing.T) {
	server, _ := newTestServer(t)
	ownerID, rawToken, token, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	beforeOwner, err := server.db.ExportOwnerData(context.Background(), token.TokenPrefix, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	beforeToken, err := server.db.APITokenByHash(tokenHash(rawToken))
	if err != nil {
		t.Fatal(err)
	}
	csrf, csrfCookie := preferencesCSRFForTest(t, server)
	form := url.Values{"csrf_token": {csrf}, "token": {rawToken}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/token/restore", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/preferences/tokens" {
		t.Fatalf("restore response = %d location=%q body=%q", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	ownerCookieSet := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == ownerTokenCookie && cookie.Value == rawToken {
			ownerCookieSet = true
			break
		}
	}
	if !ownerCookieSet {
		t.Fatal("restore response did not set the primary owner cookie")
	}
	if err := server.db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	afterToken, err := server.db.APITokenByHash(tokenHash(rawToken))
	if err != nil {
		t.Fatal(err)
	}
	afterOwner, err := server.db.ExportOwnerData(context.Background(), token.TokenPrefix, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if beforeOwner.Owner.ID != ownerID || afterOwner.Owner.ID != ownerID || !beforeOwner.Owner.LastSeenAt.Equal(afterOwner.Owner.LastSeenAt) {
		t.Fatalf("restore changed owner usage: before=%+v after=%+v", beforeOwner.Owner, afterOwner.Owner)
	}
	if beforeToken.LastUsedAt != nil || afterToken.LastUsedAt != nil {
		t.Fatalf("restore changed token usage: before=%v after=%v", beforeToken.LastUsedAt, afterToken.LastUsedAt)
	}
}

func TestOwnerTokenRestoreMergesSavedOwnerIntoRestoredOwner(t *testing.T) {
	server, _ := newTestServer(t)
	sourceOwnerID, sourceRaw, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	targetOwnerID, targetRaw, targetToken, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	linkedID, err := server.db.CreateLinkedToken(sourceOwnerID, database.APIToken{
		Kind: "linked", Name: "automation", Scope: "read", TokenHash: "merge-source-linked-hash",
		TokenPrefix: "own_merge-source", TokenLast4: "7654", TokenEnc: "encrypted-linked-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.lookupOwnerToken(context.Background(), tokenHash(sourceRaw)); err != nil {
		t.Fatal(err)
	}
	csrf, csrfCookie := preferencesCSRFForTest(t, server, sourceRaw)
	form := url.Values{"csrf_token": {csrf}, "token": {targetRaw}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/token/restore", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Accept-Language", "fr")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: sourceRaw})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/preferences/tokens" {
		t.Fatalf("merge restore response = %d location=%q body=%q", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	targetCookieSet, flashCookie := false, (*http.Cookie)(nil)
	for _, cookie := range response.Result().Cookies() {
		switch cookie.Name {
		case ownerTokenCookie:
			targetCookieSet = cookie.Value == targetRaw
		case visitorFlashCookie:
			flashCookie = cookie
		}
	}
	if !targetCookieSet || flashCookie == nil {
		t.Fatalf("merge restore cookies: target=%t flash=%#v", targetCookieSet, flashCookie)
	}
	sourcePrimary, err := server.db.APITokenByHash(tokenHash(sourceRaw))
	if err != nil || sourcePrimary.OwnerID != targetOwnerID || sourcePrimary.Kind != "linked" || sourcePrimary.Scope != "read-write" || sourcePrimary.ExpiresAt != nil || !strings.HasPrefix(sourcePrimary.Name, "Linked from this browser (") {
		t.Fatalf("merged source primary = %+v, err=%v", sourcePrimary, err)
	}
	sourceLinked, err := server.db.APITokenByID(sourceOwnerID, linkedID)
	if err == nil || sourceLinked != nil {
		t.Fatalf("source linked token still belongs to old owner: %+v err=%v", sourceLinked, err)
	}
	movedLinked, err := server.db.APITokenByID(targetOwnerID, linkedID)
	if err != nil || movedLinked.Name != "automation" || movedLinked.Scope != "read" {
		t.Fatalf("moved linked token = %+v, err=%v", movedLinked, err)
	}
	owners, _, _, _, err := server.db.ComplianceCounts(context.Background(), time.Now())
	if err != nil || owners != 1 {
		t.Fatalf("owner count after merge = %d, %v", owners, err)
	}
	movedCredential, err := server.lookupOwnerToken(context.Background(), tokenHash(sourceRaw))
	if err != nil || movedCredential.OwnerID != targetOwnerID {
		t.Fatalf("moved token cache lookup = %+v, err=%v", movedCredential, err)
	}
	redirect := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	redirect.Header.Set("Accept", "text/html")
	redirect.Header.Set("Accept-Language", "fr")
	redirect.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: targetRaw})
	redirect.AddCookie(flashCookie)
	page := httptest.NewRecorder()
	server.Router().ServeHTTP(page, redirect)
	want := i18n.T("fr", "tokens.merge_success", map[string]any{"count": 0})
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), want) {
		t.Fatalf("merge success notice = %d, want %q", page.Code, want)
	}
	if targetToken.OwnerID != targetOwnerID {
		t.Fatalf("target token owner changed: %+v", targetToken)
	}
}

func TestOwnerTokenRestoreMergeLimitKeepsBothOwners(t *testing.T) {
	server, _ := newTestServer(t)
	server.config.Server.Tokens.MaxLinked = 1
	_, sourceRaw, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	targetOwnerID, targetRaw, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.db.CreateLinkedToken(targetOwnerID, database.APIToken{
		Kind: "linked", Name: "existing", Scope: "read-write", TokenHash: "merge-target-linked-hash",
		TokenPrefix: "own_merge-target", TokenLast4: "8765", TokenEnc: "encrypted-target-token",
	}); err != nil {
		t.Fatal(err)
	}
	csrf, csrfCookie := preferencesCSRFForTest(t, server, sourceRaw)
	form := url.Values{"csrf_token": {csrf}, "token": {targetRaw}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/token/restore", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: sourceRaw})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("over-limit restore response = %d: %s", response.Code, response.Body.String())
	}
	limitFlashSeen := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == ownerTokenCookie {
			t.Fatal("over-limit restore replaced the current owner cookie")
		}
		if cookie.Name == visitorFlashCookie {
			limitFlashSeen = true
			flash := server.parseVisitorFlash(cookie.Value)
			want := i18n.T("en", "tokens.merge_limit", map[string]any{"count": 2, "limit": 1})
			if flash == nil || flash.Text != want {
				t.Fatalf("over-limit flash = %#v, want %q", flash, want)
			}
		}
	}
	if !limitFlashSeen {
		t.Fatal("over-limit restore did not set a limit notice")
	}
	if _, err := server.db.APITokenByHash(tokenHash(sourceRaw)); err != nil {
		t.Fatalf("source token was changed after limit refusal: %v", err)
	}
	if _, err := server.db.APITokenByHash(tokenHash(targetRaw)); err != nil {
		t.Fatalf("target token was changed after limit refusal: %v", err)
	}
	owners, _, _, _, err := server.db.ComplianceCounts(context.Background(), time.Now())
	if err != nil || owners != 2 {
		t.Fatalf("over-limit merge owner count = %d, %v", owners, err)
	}
}

func TestOwnerTokenAPIValidationUsesRequestLanguage(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	var payload struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	want := i18n.T("es", "web.error.token_name_required", nil)
	if response.Code != http.StatusBadRequest || payload.OK || payload.Error != "VALIDATION_FAILED" || payload.Message != want {
		t.Fatalf("Spanish token validation response = %d %+v, want %q", response.Code, payload, want)
	}
}

func TestOwnerTokenAPIRejectsEmptyExpiryFields(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Write.Requests = 1000
		cfg.Server.RateLimit.GlobalBurst = 1000
	})
	ownerID, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, req)
		return response
	}
	expiryDate := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	for _, invalidDate := range []string{`""`, `null`, `123`, `{}`, `[]`} {
		createdEmpty := request(http.MethodPost, "/api/v1/server/preferences/tokens", `{"name":"empty-date","expires_on":`+invalidDate+`}`)
		if createdEmpty.Code != http.StatusBadRequest {
			t.Fatalf("create with expires_on=%s = %d %s, want 400", invalidDate, createdEmpty.Code, createdEmpty.Body.String())
		}
	}
	for _, invalidChoice := range []string{`""`, `null`, `123`, `{}`, `[]`} {
		createdEmpty := request(http.MethodPost, "/api/v1/server/preferences/tokens", `{"name":"empty-choice","expires":`+invalidChoice+`}`)
		if createdEmpty.Code != http.StatusBadRequest {
			t.Fatalf("create with expires=%s = %d %s, want 400", invalidChoice, createdEmpty.Code, createdEmpty.Body.String())
		}
	}
	created := request(http.MethodPost, "/api/v1/server/preferences/tokens", `{"name":"dated","expires_on":"`+expiryDate+`"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create dated token = %d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil || payload.Data.ID == "" {
		t.Fatalf("created token response has no ID: %s (%v)", created.Body.String(), err)
	}
	for _, invalidDate := range []string{`""`, `null`, `123`, `{}`, `[]`} {
		updatedEmpty := request(http.MethodPatch, "/api/v1/server/preferences/tokens/"+payload.Data.ID, `{"expires_on":`+invalidDate+`}`)
		if updatedEmpty.Code != http.StatusBadRequest {
			t.Fatalf("update with expires_on=%s = %d %s, want 400", invalidDate, updatedEmpty.Code, updatedEmpty.Body.String())
		}
	}
	for _, invalidChoice := range []string{`""`, `null`, `123`, `{}`, `[]`} {
		updatedEmpty := request(http.MethodPatch, "/api/v1/server/preferences/tokens/"+payload.Data.ID, `{"expires":`+invalidChoice+`}`)
		if updatedEmpty.Code != http.StatusBadRequest {
			t.Fatalf("update with expires=%s = %d %s, want 400", invalidChoice, updatedEmpty.Code, updatedEmpty.Body.String())
		}
	}
	stored, err := server.db.APITokenByID(ownerID, payload.Data.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantExpiry, err := parseTokenExpiry(expiryDate, time.Now())
	if err != nil || stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(*wantExpiry) {
		t.Fatalf("empty expiry update changed stored expiration: got %v, want %v (%v)", stored.ExpiresAt, wantExpiry, err)
	}
}

func TestOwnerTokenPageLocalizesEverySupportedLanguage(t *testing.T) {
	cases := []struct {
		language string
		labels   []string
	}{
		{language: "en", labels: []string{"Owner tokens", "Primary token", "Linked tokens (0)", "This browser", "Create linked token", "Revoke primary token"}},
		{language: "es", labels: []string{"Tokens del propietario", "Token principal", "Tokens vinculados (0)", "Este navegador", "Crear token vinculado", "Revocar token principal"}},
		{language: "fr", labels: []string{"Jetons du propriétaire", "Jeton principal", "Jeton associé (0)", "Ce navigateur", "Créer un jeton associé", "Révoquer le jeton principal"}},
		{language: "de", labels: []string{"Inhabertoken", "Primäres Token", "Verknüpfte Tokens (0)", "Dieser Browser", "Verknüpftes Token erstellen", "Primäres Token widerrufen"}},
		{language: "ar", labels: []string{"رموز المالك", "الرمز الأساسي", "لا توجد رموز مرتبطة", "هذا المتصفح", "إنشاء رمز مرتبط", "إلغاء الرمز الأساسي"}},
		{language: "it", labels: []string{"Token del proprietario", "Token primario", "Token collegati (0)", "Questo browser", "Crea token collegato", "Revoca token primario"}},
	}
	for _, test := range cases {
		t.Run(test.language, func(t *testing.T) {
			server, _ := newTestServer(t)
			_, token, _, err := server.issueOwner()
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Accept-Language", test.language)
			request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: token})
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("token page status = %d, want 200", response.Code)
			}
			for _, label := range test.labels {
				if !strings.Contains(response.Body.String(), label) {
					t.Errorf("%s token page is missing translated label %q", test.language, label)
				}
			}
		})
	}
}

func TestPrimaryTokenRotationSetsLocalizedSuccessFlash(t *testing.T) {
	server, _ := newTestServer(t)
	_, raw, token, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := &http.Cookie{Name: ownerTokenCookie, Value: raw}
	page := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	page.Header.Set("Accept", "text/html")
	page.AddCookie(ownerCookie)
	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, page)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("token page did not provide CSRF state")
	}

	request := httptest.NewRequest(http.MethodPost, "/server/preferences/token/rotate", strings.NewReader("csrf_token="+csrf+"&confirm="+token.TokenLast4))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept-Language", "fr")
	request.AddCookie(ownerCookie)
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/preferences/tokens#primary" {
		t.Fatalf("primary token rotation = %d location %q: %s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	var flash *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == visitorFlashCookie {
			flash = cookie
		}
	}
	if flash == nil || flash.MaxAge <= 0 || server.parseVisitorFlash(flash.Value) == nil || server.parseVisitorFlash(flash.Value).Key != "web.toast.token_rotated" {
		t.Fatalf("primary token rotation flash = %#v", flash)
	}

	redirect := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	redirect.Header.Set("Accept", "text/html")
	redirect.Header.Set("Accept-Language", "fr")
	redirect.AddCookie(flash)
	redirectResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(redirectResponse, redirect)
	want := i18n.T("fr", "web.toast.token_rotated", nil)
	if redirectResponse.Code != http.StatusOK || !strings.Contains(redirectResponse.Body.String(), want) {
		t.Fatalf("localized token rotation flash = %d, want %q", redirectResponse.Code, want)
	}
}
