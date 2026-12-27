package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

func TestCSRFTokenUsesCurrentAndGracePeriodSecrets(t *testing.T) {
	current := []byte("0123456789abcdef0123456789abcdef")
	previous := []byte("abcdef0123456789abcdef0123456789")
	ownerToken := "own_test-owner-token"
	nonce := []byte("0123456789abcdef0123456789abcdef")
	defer ConfigureCSRFSecrets(testCSRFSecret, nil, time.Time{})
	ConfigureCSRFSecrets(current, previous, time.Now().Add(time.Minute))

	currentToken := csrfTokenForNonce(nonce, ownerToken)
	previousToken := tokenForCSRFSecret(nonce, ownerToken, previous)
	if !validCSRFToken(currentToken, ownerToken, time.Now()) {
		t.Fatal("token signed by current CSRF secret was rejected")
	}
	if len(currentToken) != 86 {
		t.Fatalf("CSRF token length = %d, want 86", len(currentToken))
	}
	decoded, err := base64.RawURLEncoding.DecodeString(currentToken)
	if err != nil || len(decoded) != 64 {
		t.Fatalf("CSRF token payload length = %d, decode error = %v; want 64 bytes", len(decoded), err)
	}
	expectedMAC := hmac.New(sha256.New, current)
	_, _ = expectedMAC.Write([]byte("csrf-v1\x00"))
	var fieldLength [4]byte
	binary.BigEndian.PutUint32(fieldLength[:], uint32(len(ownerToken)))
	_, _ = expectedMAC.Write(fieldLength[:])
	_, _ = expectedMAC.Write([]byte(ownerToken))
	binary.BigEndian.PutUint32(fieldLength[:], uint32(len(nonce)))
	_, _ = expectedMAC.Write(fieldLength[:])
	_, _ = expectedMAC.Write(nonce)
	if !hmac.Equal(decoded[32:], expectedMAC.Sum(nil)) {
		t.Fatal("CSRF token MAC does not match the domain-separated, length-prefixed contract")
	}
	if !validCSRFToken(previousToken, ownerToken, time.Now()) {
		t.Fatal("token signed by previous CSRF secret was rejected during grace")
	}
	if validCSRFToken(previousToken, ownerToken, time.Now().Add(2*time.Minute)) {
		t.Fatal("token signed by previous CSRF secret was accepted after grace")
	}
	if validCSRFToken(currentToken[:len(currentToken)-2]+"00", ownerToken, time.Now()) {
		t.Fatal("tampered CSRF token was accepted")
	}
	if validCSRFToken(currentToken, "own_different-owner-token", time.Now()) {
		t.Fatal("CSRF token was accepted for a different owner-cookie binding")
	}
	request := httptest.NewRequest("POST", "/server/preferences", nil)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: ownerToken})
	if !validCSRFValues(currentToken, currentToken, csrfOwnerToken(request), time.Now()) {
		t.Fatal("CSRF token failed with its matching owner cookie")
	}
	if validCSRFToken(currentToken+"=", ownerToken, time.Now()) {
		t.Fatal("padded non-canonical base64url CSRF token was accepted")
	}
	if validCSRFToken(hex.EncodeToString(make([]byte, 32)), ownerToken, time.Now()) {
		t.Fatal("legacy hex CSRF token was accepted")
	}
}

func TestCSRFCookieSecureAndRequestBypassSettings(t *testing.T) {
	cfg := config.DefaultConfig()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	if csrfCookieSecure(request, cfg) {
		t.Fatal("auto CSRF Secure flag was set on HTTP")
	}
	request = httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
	if !csrfCookieSecure(request, cfg) {
		t.Fatal("auto CSRF Secure flag was not set on HTTPS")
	}
	cfg.Web.CSRF.Secure = "true"
	request = httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	if !csrfCookieSecure(request, cfg) {
		t.Fatal("explicit CSRF Secure setting was ignored")
	}
	request = request.WithContext(context.WithValue(request.Context(), i2pRequestKey{}, "service.b32.i2p"))
	if csrfCookieSecure(request, cfg) {
		t.Fatal("I2P CSRF cookie used the Secure flag")
	}
	cfg.Web.CSRF.ExemptPaths = []string{"/external/*"}
	request = httptest.NewRequest(http.MethodPost, "http://example.test/external/hook", nil)
	if !csrfRequestBypassed(request, cfg) {
		t.Fatal("configured frontend exemption did not bypass CSRF")
	}
	request = httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/zipcodes", nil)
	if !csrfRequestBypassed(request, cfg) {
		t.Fatal("backend API route was not outside CSRF scope")
	}
	request = httptest.NewRequest(http.MethodPost, "http://example.test/server/preferences", nil)
	request.Header.Set("Authorization", "Bearer operator-token")
	if !csrfRequestBypassed(request, cfg) {
		t.Fatal("Bearer-authenticated request was not outside CSRF validation")
	}
	cfg.Web.CSRF.Enabled = false
	request.Header.Del("Authorization")
	if !csrfRequestBypassed(request, cfg) {
		t.Fatal("disabled CSRF configuration did not bypass validation")
	}
}

func TestTokenViewCookieUsesPersistedSigningSecretAndGracePeriod(t *testing.T) {
	server, db := newTestServer(t)
	current := "0123456789abcdef0123456789abcdef"
	previous := "abcdef0123456789abcdef0123456789"
	if err := db.SetAppSecret("cookie_signing_key", base64.StdEncoding.EncodeToString([]byte(current))); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("cookie_signing_key_previous", base64.StdEncoding.EncodeToString([]byte(previous))); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("cookie_signing_key_previous_until", time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	signed := server.signTokenViewCookie("token-card")
	if got := server.verifyTokenViewCookie(signed); got != "token-card" {
		t.Fatalf("current-key cookie verification = %q", got)
	}
	previousCookie := signedWithKey("token-card", []byte(previous))
	if got := server.verifyTokenViewCookie(previousCookie); got != "token-card" {
		t.Fatalf("previous-key cookie verification during grace = %q", got)
	}
	if got := server.verifyTokenViewCookie(previousCookie + "x"); got != "" {
		t.Fatalf("tampered cookie verified as %q", got)
	}
	if err := db.SetAppSecret("cookie_signing_key_previous_until", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if got := server.verifyTokenViewCookie(previousCookie); got != "" {
		t.Fatalf("previous-key cookie verified after grace as %q", got)
	}

	response := httptest.NewRecorder()
	server.setTokenViewCookie(response, httptest.NewRequest("GET", "/server/preferences/tokens", nil), "token-card")
	if len(response.Result().Cookies()) != 1 || response.Result().Cookies()[0].Value != signed {
		t.Fatal("token view cookie did not use the persisted current signing key")
	}
}

func tokenForCSRFSecret(nonce []byte, ownerToken string, secret []byte) string {
	mac := csrfMAC(secret, ownerToken, nonce)
	return base64.RawURLEncoding.EncodeToString(append(append([]byte(nil), nonce...), mac...))
}

func signedWithKey(value string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return value + "." + hex.EncodeToString(mac.Sum(nil))
}
