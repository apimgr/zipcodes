package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCSRFTokenUsesCurrentAndGracePeriodSecrets(t *testing.T) {
	current := []byte("0123456789abcdef0123456789abcdef")
	previous := []byte("abcdef0123456789abcdef0123456789")
	defer ConfigureCSRFSecrets(testCSRFSecret, nil, time.Time{})
	ConfigureCSRFSecrets(current, previous, time.Now().Add(time.Minute))

	currentToken := csrfTokenForNonce([]byte("0123456789abcdef"))
	previousToken := tokenForCSRFSecret([]byte("0123456789abcdef"), previous)
	if !validCSRFToken(currentToken, time.Now()) {
		t.Fatal("token signed by current CSRF secret was rejected")
	}
	if !validCSRFToken(previousToken, time.Now()) {
		t.Fatal("token signed by previous CSRF secret was rejected during grace")
	}
	if validCSRFToken(previousToken, time.Now().Add(2*time.Minute)) {
		t.Fatal("token signed by previous CSRF secret was accepted after grace")
	}
	if validCSRFToken(currentToken[:len(currentToken)-2]+"00", time.Now()) {
		t.Fatal("tampered CSRF token was accepted")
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

func tokenForCSRFSecret(nonce, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(nonce)
	return hex.EncodeToString(append(append([]byte(nil), nonce...), mac.Sum(nil)[:16]...))
}

func signedWithKey(value string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return value + "." + hex.EncodeToString(mac.Sum(nil))
}
