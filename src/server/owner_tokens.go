package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/go-chi/chi/v5"
)

const (
	ownerTokenCookie = "zipcodes_owner_token_qwhzkfta"
	tokenViewCookie  = "zipcodes_token_view"
	cliUserAgent     = projectpaths.ProjectName + "-cli/"
)

var linkedTokenNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)

func validLinkedTokenName(value string) bool {
	return linkedTokenNamePattern.MatchString(strings.TrimSpace(value)) && value == strings.TrimSpace(value)
}

func parseTokenExpiry(value string, now time.Time) (*time.Time, error) {
	switch value {
	case "", "never":
		return nil, nil
	case "7d", "30d", "90d", "1y":
		days := map[string]time.Duration{"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour, "1y": 365 * 24 * time.Hour}[value]
		expires := now.UTC().Add(days)
		return &expires, nil
	default:
		date, err := time.Parse("2006-01-02", value)
		if err != nil || date.Before(time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)) {
			return nil, fmt.Errorf("expiry must be never, a supported duration, or today or a future UTC date")
		}
		date = date.UTC().AddDate(0, 0, 1)
		return &date, nil
	}
}

func validTokenExpiryChoice(value string) bool {
	switch value {
	case "never", "7d", "30d", "90d", "1y":
		return true
	default:
		return false
	}
}

func tokenExpiryDateValue(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return "", false
	}
	return value, true
}

func tokenExpiryChoiceValue(raw json.RawMessage) (string, bool, bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", true, false
	}
	return value, true, validTokenExpiryChoice(value)
}

func (s *Server) newLinkedToken(ownerID, name, scope string, expiresAt *time.Time) (string, database.APIToken, error) {
	raw, err := randomBase62Token("own_")
	if err != nil {
		return "", database.APIToken{}, err
	}
	encrypted, err := s.encryptToken(raw)
	if err != nil {
		return "", database.APIToken{}, err
	}
	id, err := database.NewAPITokenID()
	if err != nil {
		return "", database.APIToken{}, err
	}
	token := database.APIToken{ID: id, OwnerID: ownerID, Kind: "linked", Name: name, Scope: scope, TokenHash: tokenHash(raw), TokenPrefix: raw[:12], TokenLast4: raw[len(raw)-4:], TokenEnc: encrypted, ExpiresAt: expiresAt}
	return raw, token, nil
}

func (s *Server) createLinkedToken(w http.ResponseWriter, r *http.Request, ownerID, name, scope, expiry string, apiResponse bool) error {
	if !validLinkedTokenName(name) {
		return fmt.Errorf("a valid token name is required")
	}
	if scope == "" {
		scope = "read-write"
	}
	if scope != "read" && scope != "read-write" {
		return fmt.Errorf("scope must be read or read-write")
	}
	expiresAt, err := parseTokenExpiry(expiry, time.Now())
	if err != nil {
		return err
	}
	maximum := s.configSnapshot().Server.Tokens.MaxLinked
	raw, token, err := s.newLinkedToken(ownerID, name, scope, expiresAt)
	if err != nil {
		return fmt.Errorf("token creation is temporarily unavailable")
	}
	token.ID, err = s.db.CreateLinkedTokenLimited(ownerID, token, maximum, time.Now())
	if err != nil {
		if errors.Is(err, database.ErrLinkedTokenLimit) {
			return err
		}
		return fmt.Errorf("token name may already exist")
	}
	createdToken, err := s.db.APITokenByID(ownerID, token.ID)
	if err != nil {
		return fmt.Errorf("token creation is temporarily unavailable")
	}
	token = *createdToken
	s.auditTokenEvent(r, "token.created", ownerID, token.TokenPrefix, "linked")
	if apiResponse {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusCreated, map[string]any{"ok": true, "data": linkedTokenResponse(token, time.Now(), raw)})
		return nil
	}
	s.setTokenViewCookie(w, r, token.ID)
	s.setVisitorFlash(w, r, "success", "web.toast.token_created")
	http.Redirect(w, r, "/server/preferences/tokens#token-"+token.ID, http.StatusSeeOther)
	return nil
}

func (s *Server) tokenCookiePresent(r *http.Request) bool {
	cookie, err := r.Cookie(ownerTokenCookie)
	return err == nil && cookie.Value != ""
}

type ownerCredential struct {
	OwnerID string
	Token   *database.APIToken
	Primary bool
	Admin   bool
}

type tokenActionTemplateData struct {
	Lang, BaseURL, CSRF, Action, LabelKey, Confirm, Class string
}

type ownerTokenTemplateItem struct {
	ID, Name, Badge, StatusText, ScopeText, Masked string
	Created, LastUsed, Expires, Raw                string
	Reveal, Rotate, Revoke                         tokenActionTemplateData
}

type ownerTokensPageData struct {
	Lang, CSRF, LinkedHeading                                                                string
	PrimaryExists                                                                            bool
	PrimaryMasked, PrimaryRaw, RotateConfirm, RevokePrimaryDescription, RevokePrimaryConfirm string
	RevealPrimary, ForgetBrowser                                                             tokenActionTemplateData
	Linked                                                                                   []ownerTokenTemplateItem
	ExpiryOptions                                                                            []preferenceOption
}

func randomBase62Token(prefix string) (string, error) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	characters := make([]byte, 32)
	buffer := make([]byte, 64)
	for filled := 0; filled < len(characters); {
		if _, err := rand.Read(buffer); err != nil {
			return "", err
		}
		for _, candidate := range buffer {
			if candidate >= 248 {
				continue
			}
			characters[filled] = alphabet[int(candidate)%len(alphabet)]
			filled++
			if filled == len(characters) {
				break
			}
		}
	}
	return prefix + string(characters), nil
}

func tokenHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func newOwnerID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func (s *Server) encryptToken(value string) (string, error) {
	key, err := hex.DecodeString(s.configSnapshot().Secrets.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		return "", fmt.Errorf("invalid token encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nonce, nonce, []byte(value), nil)
	return base64.RawStdEncoding.EncodeToString(ciphertext), nil
}

func (s *Server) decryptToken(value string) (string, error) {
	key, err := hex.DecodeString(s.configSnapshot().Secrets.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		return "", fmt.Errorf("invalid token encryption key")
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(ciphertext) < gcm.NonceSize() {
		return "", fmt.Errorf("invalid encrypted token")
	}
	nonce, sealed := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	plain, currentErr := gcm.Open(nil, nonce, sealed, nil)
	if currentErr == nil {
		return string(plain), nil
	}
	logDecryptFailure := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ids, lookupErr := s.db.TokenIDsByCiphertext(ctx, value)
		if lookupErr != nil || len(ids) == 0 {
			log.Printf("security.decrypt_failed table=api_tokens row_id=unknown")
			return
		}
		for _, id := range ids {
			log.Printf("security.decrypt_failed table=api_tokens row_id=%s", id)
		}
	}
	previousWrapped, found, err := s.db.GetAppSecret("encryption_key_previous")
	if err != nil || !found {
		logDecryptFailure()
		return "", currentErr
	}
	previousUntil, found, err := s.db.GetAppSecret("encryption_key_previous_until")
	if err != nil || !found {
		logDecryptFailure()
		return "", currentErr
	}
	expires, err := time.Parse(time.RFC3339Nano, previousUntil)
	if err != nil || !time.Now().Before(expires) {
		logDecryptFailure()
		return "", currentErr
	}
	wrapped, err := base64.RawStdEncoding.DecodeString(previousWrapped)
	if err != nil {
		logDecryptFailure()
		return "", currentErr
	}
	previousKey, err := projectsecurity.DecryptAESGCM(key, wrapped)
	if err != nil || len(previousKey) != 32 {
		logDecryptFailure()
		return "", currentErr
	}
	previousBlock, err := aes.NewCipher(previousKey)
	if err != nil {
		logDecryptFailure()
		return "", currentErr
	}
	previousGCM, err := cipher.NewGCM(previousBlock)
	if err != nil || len(ciphertext) < previousGCM.NonceSize() {
		logDecryptFailure()
		return "", currentErr
	}
	plain, err = previousGCM.Open(nil, ciphertext[:previousGCM.NonceSize()], ciphertext[previousGCM.NonceSize():], nil)
	if err != nil {
		logDecryptFailure()
		return "", currentErr
	}
	reencrypted, err := s.encryptToken(string(plain))
	if err != nil {
		return "", fmt.Errorf("encrypt token with current key: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.db.ReencryptTokenValue(ctx, value, reencrypted); err != nil {
		return "", fmt.Errorf("reencrypt token with current key: %w", err)
	}
	return string(plain), nil
}

func (s *Server) newPrimaryToken(ownerID string) (string, database.APIToken, error) {
	raw, err := randomBase62Token("own_")
	if err != nil {
		return "", database.APIToken{}, err
	}
	encrypted, err := s.encryptToken(raw)
	if err != nil {
		return "", database.APIToken{}, err
	}
	id, err := database.NewAPITokenID()
	if err != nil {
		return "", database.APIToken{}, err
	}
	token := database.APIToken{ID: id, OwnerID: ownerID, Kind: "primary", Scope: "global", TokenHash: tokenHash(raw), TokenPrefix: raw[:12], TokenLast4: raw[len(raw)-4:], TokenEnc: encrypted}
	return raw, token, nil
}

func (s *Server) issueOwner() (string, string, database.APIToken, error) {
	ownerID, err := newOwnerID()
	if err != nil {
		return "", "", database.APIToken{}, err
	}
	raw, token, err := s.newPrimaryToken(ownerID)
	if err != nil {
		return "", "", database.APIToken{}, err
	}
	if err := s.db.CreateOwnerWithPrimaryToken(ownerID, token); err != nil {
		return "", "", database.APIToken{}, err
	}
	return ownerID, raw, token, nil
}

func (s *Server) resolveOwnerCredential(r *http.Request, allowCookie bool) (credential *ownerCredential, authErr error) {
	return s.resolveOwnerCredentialWithUsage(r, allowCookie, true)
}

func (s *Server) resolveOwnerCredentialWithUsage(r *http.Request, allowCookie, recordUsage bool) (credential *ownerCredential, authErr error) {
	raw := ""
	method := "bearer"
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	attempted := header != ""
	credentialRejected := false
	defer func() {
		status := "failed"
		if authErr == nil {
			status = "success"
		} else if attempted && credentialRejected {
			if rateLimitErr := s.recordFailedAuthentication(r, raw); rateLimitErr != nil {
				authErr = rateLimitErr
			}
		}
		metrics.AuthAttempts.WithLabelValues(method, status).Inc()
	}()
	if header != "" {
		parts := strings.Fields(header)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			credentialRejected = true
			return nil, fmt.Errorf("invalid authorization")
		}
		raw = parts[1]
	} else if allowCookie {
		if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
			attempted = true
			raw = cookie.Value
			method = "owner_cookie"
		}
	}
	if strings.HasPrefix(raw, "adm_") {
		method = "operator_token"
	} else if strings.HasPrefix(raw, "own_") {
		method = "owner_token"
	}
	if raw == "" {
		credentialRejected = attempted
		return nil, fmt.Errorf("missing token")
	}
	if strings.HasPrefix(raw, "adm_") {
		cfg := s.configSnapshot()
		if !operatorTokenUsable(cfg) {
			credentialRejected = true
			return nil, fmt.Errorf("invalid token")
		}
		provided := []byte(tokenHash(raw))
		expected := []byte(tokenHash(cfg.Secrets.Server.Token))
		if subtle.ConstantTimeCompare(provided, expected) == 1 {
			return &ownerCredential{Admin: true}, nil
		}
		credentialRejected = true
		return nil, fmt.Errorf("invalid token")
	}
	if !strings.HasPrefix(raw, "own_") {
		credentialRejected = true
		return nil, fmt.Errorf("invalid token")
	}
	token, err := s.lookupOwnerToken(r.Context(), tokenHash(raw))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			credentialRejected = true
			return nil, fmt.Errorf("invalid token")
		}
		return nil, fmt.Errorf("look up owner token: %w", err)
	}
	if !token.ActiveAt(time.Now()) {
		credentialRejected = true
		return nil, fmt.Errorf("invalid token")
	}
	if recordUsage {
		if err := s.db.TouchAPIToken(token.ID, time.Now()); err != nil {
			return nil, err
		}
	}
	return &ownerCredential{OwnerID: token.OwnerID, Token: token, Primary: token.Kind == "primary"}, nil
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		if header != "" {
			if err := s.recordFailedAuthentication(r, ""); err != nil && s.writeAuthRateLimitError(w, r, err) {
				return
			}
		}
		metrics.AuthAttempts.WithLabelValues("token_check", "failed").Inc()
		respondError(w, http.StatusUnauthorized, "A valid bearer token is required")
		return
	}
	raw := parts[1]
	kind := ""
	var revokedLinked *database.APIToken
	if strings.HasPrefix(raw, "adm_") {
		cfg := s.configSnapshot()
		provided := []byte(tokenHash(raw))
		expected := []byte(tokenHash(cfg.Secrets.Server.Token))
		if operatorTokenUsable(cfg) && subtle.ConstantTimeCompare(provided, expected) == 1 {
			kind = "operator"
		}
	} else if strings.HasPrefix(raw, "own_") {
		token, err := s.lookupOwnerToken(r.Context(), tokenHash(raw))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusServiceUnavailable, "Token validation is temporarily unavailable")
			return
		}
		if err == nil {
			if token.Kind == "linked" && token.RevokedAt != nil {
				revokedLinked = token
			} else if token.ActiveAt(time.Now()) {
				kind = "owner"
			}
		}
	}
	if kind == "" {
		if err := s.recordFailedAuthentication(r, raw); err != nil && s.writeAuthRateLimitError(w, r, err) {
			return
		}
		metrics.AuthAttempts.WithLabelValues("token_check", "failed").Inc()
		if revokedLinked != nil {
			if strings.HasPrefix(r.UserAgent(), cliUserAgent) {
				if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "cli.token_revoked_detected", "cli", s.auditClientIP(r), r.UserAgent(), "token", revokedLinked.TokenPrefix, map[string]any{"token_prefix": revokedLinked.TokenPrefix}, false); err != nil {
					log.Printf("could not record revoked CLI token detection event")
				}
			}
			respondJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "TOKEN_REVOKED", "message": i18n.T(i18n.FromContext(r.Context()), "errors.unauthorized", nil), "details": map[string]any{}})
			return
		}
		respondError(w, http.StatusUnauthorized, "The bearer token is invalid or expired")
		return
	}
	metrics.AuthAttempts.WithLabelValues("token_check", "success").Inc()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"kind": kind}})
}

func requirePrimaryCredential(credential *ownerCredential) error {
	if credential == nil || credential.Admin || !credential.Primary || credential.OwnerID == "" {
		return fmt.Errorf("primary token required")
	}
	return nil
}

func writePrimaryCredentialError(w http.ResponseWriter, r *http.Request, credential *ownerCredential, authErr error) {
	if authErr != nil {
		if writeAuthenticationRateLimitError(w, r, authErr) {
			return
		}
		if authErr.Error() != "missing token" && authErr.Error() != "invalid token" && authErr.Error() != "invalid authorization" {
			writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token validation is temporarily unavailable")
			return
		}
		challenge := `Bearer realm="zipcodes"`
		if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			challenge += `, error="invalid_token"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeTokenError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "A valid primary owner token is required")
		return
	}
	if requirePrimaryCredential(credential) != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		writeTokenError(w, r, http.StatusForbidden, "FORBIDDEN", "Primary token required")
	}
}

func (s *Server) setOwnerCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := 365 * 24 * 60 * 60
	configured := strings.TrimSpace(s.configSnapshot().Server.Tokens.CookieMaxAge)
	if configured != "" {
		if configured == "1y" {
			maxAge = 365 * 24 * 60 * 60
		} else if duration, err := time.ParseDuration(configured); err == nil && duration > 0 {
			maxAge = int(duration.Seconds())
		}
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookie, Value: token, Path: "/", MaxAge: maxAge, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) clearOwnerCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookie, Value: "", Path: "/", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) refreshOwnerCookie(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(ownerTokenCookie); err == nil && cookie.Value != "" {
		s.setOwnerCookie(w, r, cookie.Value)
	}
}

func (s *Server) setTokenViewCookie(w http.ResponseWriter, r *http.Request, card string) {
	value := s.signTokenViewCookie(card)
	http.SetCookie(w, &http.Cookie{Name: tokenViewCookie, Value: value, Path: "/server/preferences/tokens", MaxAge: 60, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) signTokenViewCookie(card string) string {
	value, found, err := s.db.GetAppSecret("cookie_signing_key")
	if err != nil || !found {
		return ""
	}
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != 32 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(card))
	return card + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyTokenViewCookie(value string) string {
	separator := strings.LastIndexByte(value, '.')
	if separator < 1 {
		return ""
	}
	card, encodedMAC := value[:separator], value[separator+1:]
	provided, err := hex.DecodeString(encodedMAC)
	if err != nil {
		return ""
	}
	current, found, err := s.db.GetAppSecret("cookie_signing_key")
	if err != nil || !found {
		return ""
	}
	currentKey, err := base64.StdEncoding.DecodeString(current)
	if err != nil || len(currentKey) != 32 {
		return ""
	}
	keys := [][]byte{currentKey}
	previousText, hasPrevious, previousErr := s.db.GetAppSecret("cookie_signing_key_previous")
	untilText, hasUntil, untilErr := s.db.GetAppSecret("cookie_signing_key_previous_until")
	if previousErr == nil && untilErr == nil && hasPrevious && hasUntil {
		if until, parseErr := time.Parse(time.RFC3339Nano, untilText); parseErr == nil && time.Now().Before(until) {
			if previous, decodeErr := base64.StdEncoding.DecodeString(previousText); decodeErr == nil && len(previous) == 32 {
				keys = append(keys, previous)
			}
		}
	}
	for _, key := range keys {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(card))
		if subtle.ConstantTimeCompare(provided, mac.Sum(nil)) == 1 {
			return card
		}
	}
	return ""
}

func (s *Server) clearTokenViewCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: tokenViewCookie, Value: "", Path: "/server/preferences/tokens", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) auditTokenEvent(r *http.Request, action, ownerID, prefix, source string) {
	details := map[string]any{"owner_id": ownerID, "token_prefix": prefix}
	if source != "" {
		details["source"] = source
	}
	if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", action, auditRequestSource(r), s.auditClientIP(r), r.UserAgent(), "owner", ownerID, details, true); err != nil {
		log.Printf("could not record token audit event %s", action)
	}
}

func (s *Server) auditOwnerRevoke(r *http.Request, ownerID, prefix, source string, tokens, resources int) {
	details := map[string]any{"scope": "owner", "token_prefix": prefix, "tokens_deleted": tokens, "resources_deleted": resources, "source": source}
	if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "token.revoked", source, s.auditClientIP(r), r.UserAgent(), "owner", ownerID, details, true); err != nil {
		log.Printf("could not record token audit event token.revoked")
	}
}

func auditRequestSource(r *http.Request) string {
	if r != nil {
		if isMCP, _ := r.Context().Value(mcpAuditRequestKey{}).(bool); isMCP {
			return "mcp"
		}
	}
	if r != nil && (r.URL.Path == "/mcp" || r.URL.Path == "/api/mcp" || r.URL.Path == "/server/mcp") {
		return "mcp"
	}
	if r != nil && strings.HasPrefix(r.URL.Path, "/api/") {
		return "api"
	}
	return "web"
}

func (s *Server) handleIssuePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimit(w, r) {
		return
	}
	credential, authErr := s.resolveOwnerCredential(r, false)
	if authErr != nil && s.writeAuthRateLimitError(w, r, authErr) {
		return
	}
	if authErr == nil && credential != nil {
		writeTokenError(w, r, http.StatusConflict, "CONFLICT", "A token is already associated with this request")
		return
	}
	ownerID, raw, token, err := s.issueOwner()
	if err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token issuance is temporarily unavailable")
		return
	}
	s.auditTokenEvent(r, "token.created", ownerID, token.TokenPrefix, "issue")
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusCreated, map[string]any{"ok": true, "data": map[string]string{"owner_token": raw}})
}

func (s *Server) handleListTokensAPI(w http.ResponseWriter, r *http.Request) {
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	tokens, err := s.db.ListAPITokens(credential.OwnerID)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Token data is temporarily unavailable")
		return
	}
	var primary *database.APIToken
	linked := make([]database.APIToken, 0, len(tokens))
	for i := range tokens {
		tokens[i].Status = tokenDisplayStatus(&tokens[i], time.Now())
		tokens[i].TokenMasked = tokenMasked(&tokens[i])
		switch tokens[i].Kind {
		case "primary":
			primary = &tokens[i]
		case "linked":
			linked = append(linked, tokens[i])
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"primary": primary, "linked": linked, "max_linked": s.configSnapshot().Server.Tokens.MaxLinked}})
}

func (s *Server) handleRevealPrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, false)) {
		return
	}
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	token, err := s.db.APITokenByID(credential.OwnerID, credential.Token.ID)
	if err != nil {
		writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	raw, err := s.decryptToken(token.TokenEnc)
	if err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token data is temporarily unavailable")
		return
	}
	s.auditTokenEvent(r, "token.revealed", credential.OwnerID, token.TokenPrefix, "")
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"owner_token": raw}})
}

func (s *Server) handleRotatePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, false)) {
		return
	}
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if decodeJSONBody(r, &body) != nil || subtle.ConstantTimeCompare([]byte(body.Confirm), []byte(credential.Token.TokenLast4)) != 1 {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Confirmation is required")
		return
	}
	raw, replacement, err := s.newPrimaryToken(credential.OwnerID)
	if err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token rotation is temporarily unavailable")
		return
	}
	if err := s.db.ReplaceAPIToken(credential.Token.ID, replacement.TokenHash, replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc, time.Now()); err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token rotation is temporarily unavailable")
		return
	}
	s.invalidateOwnerTokenCache(r.Context(), credential.Token.TokenHash)
	s.auditTokenEvent(r, "token.rotated", credential.OwnerID, replacement.TokenPrefix, "")
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"owner_token": raw}})
}

func (s *Server) handleRevokePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimit(w, r) {
		return
	}
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if decodeJSONBody(r, &body) != nil || subtle.ConstantTimeCompare([]byte(body.Confirm), []byte(credential.Token.TokenLast4)) != 1 {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Confirmation is required")
		return
	}
	tokens, resources, err := s.db.CountOwnerTokens(credential.OwnerID)
	if err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Owner data is temporarily unavailable")
		return
	}
	ownerTokens, err := s.db.ListAPITokens(credential.OwnerID)
	if err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Owner data is temporarily unavailable")
		return
	}
	if err := s.db.DeleteOwner(credential.OwnerID); err != nil {
		writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Owner data is temporarily unavailable")
		return
	}
	for _, token := range ownerTokens {
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
	}
	s.auditOwnerRevoke(r, credential.OwnerID, credential.Token.TokenPrefix, "api", tokens, resources)
	s.setClearSiteData(w, true)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]int{"tokens": tokens, "resources": resources}})
}

func (s *Server) handleCreateLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	var body struct {
		Name      string          `json:"name"`
		Scope     string          `json:"scope"`
		Expires   json.RawMessage `json:"expires"`
		ExpiresOn json.RawMessage `json:"expires_on"`
	}
	if decodeJSONBody(r, &body) != nil || !validLinkedTokenName(body.Name) {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "A valid token name is required")
		return
	}
	expiresOn, validExpiresOn := tokenExpiryDateValue(body.ExpiresOn)
	expires, hasExpiry, validExpiry := tokenExpiryChoiceValue(body.Expires)
	if !validExpiry {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Use a supported expires value or expires_on date")
		return
	}
	if !validExpiresOn {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Use a supported expires value or expires_on date")
		return
	}
	if hasExpiry && len(body.ExpiresOn) > 0 {
		writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Use expires or expires_on, not both")
		return
	}
	expiry := "never"
	if hasExpiry {
		expiry = expires
	} else if len(body.ExpiresOn) > 0 {
		expiry = expiresOn
	}
	if err := s.createLinkedToken(w, r, credential.OwnerID, body.Name, body.Scope, expiry, true); err != nil {
		if errors.Is(err, database.ErrLinkedTokenLimit) || strings.Contains(err.Error(), "already exist") {
			writeTokenError(w, r, http.StatusConflict, "CONFLICT", err.Error())
		} else {
			writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
		}
	}
}

func ownerTokenAction(r *http.Request) string {
	if action := chi.URLParam(r, "action"); action != "" {
		return action
	}
	path := strings.TrimRight(r.URL.Path, "/")
	if separator := strings.LastIndex(path, "/"); separator >= 0 {
		return path[separator+1:]
	}
	return path
}

func (s *Server) handleLinkedTokenActionAPI(w http.ResponseWriter, r *http.Request) {
	action := ownerTokenAction(r)
	if (action == "reveal" || action == "rotate") && !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, false)) {
		return
	}
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil || requirePrimaryCredential(credential) != nil {
		writePrimaryCredentialError(w, r, credential, err)
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
		return
	}
	token, err := s.db.APITokenByID(credential.OwnerID, id)
	if err != nil || token.Kind != "linked" {
		writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
		return
	}
	switch r.Method {
	case http.MethodPost:
		switch action {
		case "reveal":
			if !token.ActiveAt(time.Now()) {
				writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
				return
			}
			raw, err := s.decryptToken(token.TokenEnc)
			if err != nil {
				writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token data is temporarily unavailable")
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			s.auditTokenEvent(r, "token.revealed", credential.OwnerID, token.TokenPrefix, "")
			token.Status = tokenDisplayStatus(token, time.Now())
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": linkedTokenResponse(*token, time.Now(), raw)})
		case "rotate":
			var body struct {
				Confirm string `json:"confirm"`
			}
			if decodeJSONBody(r, &body) != nil || subtle.ConstantTimeCompare([]byte(body.Confirm), []byte(token.TokenLast4)) != 1 {
				writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Confirmation is required")
				return
			}
			raw, replacement, err := s.newLinkedToken(credential.OwnerID, token.Name, token.Scope, token.ExpiresAt)
			if err != nil || s.db.ReplaceAPIToken(token.ID, replacement.TokenHash, replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc, time.Now()) != nil {
				writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token rotation is temporarily unavailable")
				return
			}
			s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
			s.auditTokenEvent(r, "token.rotated", credential.OwnerID, replacement.TokenPrefix, "")
			token.TokenPrefix, token.TokenLast4, token.TokenEnc = replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc
			token.Status = tokenDisplayStatus(token, time.Now())
			w.Header().Set("Cache-Control", "no-store")
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": linkedTokenResponse(*token, time.Now(), raw)})
		case "update":
			writeTokenError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Use PATCH to update a linked token")
		default:
			writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
		}
	case http.MethodPatch:
		var body struct {
			Name      *string         `json:"name"`
			Expires   json.RawMessage `json:"expires"`
			ExpiresOn json.RawMessage `json:"expires_on"`
		}
		if decodeJSONBody(r, &body) != nil {
			writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Provide name, expires, or expires_on; use only one expiry field")
			return
		}
		expiryChoice, hasExpiry, validExpiry := tokenExpiryChoiceValue(body.Expires)
		if (body.Name == nil && !hasExpiry && len(body.ExpiresOn) == 0) || (hasExpiry && len(body.ExpiresOn) > 0) {
			writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Provide name, expires, or expires_on; use only one expiry field")
			return
		}
		if !validExpiry {
			writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Use a supported expires value or expires_on date")
			return
		}
		expiresOn, validExpiresOn := tokenExpiryDateValue(body.ExpiresOn)
		if !validExpiresOn {
			writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Use a supported expires value or expires_on date")
			return
		}
		name := token.Name
		if body.Name != nil {
			if !validLinkedTokenName(*body.Name) {
				writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "A valid token name is required")
				return
			}
			name = *body.Name
		}
		expires := token.ExpiresAt
		if hasExpiry || len(body.ExpiresOn) > 0 {
			var value string
			if hasExpiry {
				value = expiryChoice
			} else {
				value = expiresOn
			}
			expires, err = parseTokenExpiry(value, time.Now())
			if err != nil {
				writeTokenError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
				return
			}
		}
		if err := s.db.UpdateLinkedToken(credential.OwnerID, token.ID, name, expires); err != nil {
			writeTokenError(w, r, http.StatusConflict, "CONFLICT", "Token name is already in use or the token could not be updated")
			return
		}
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
		updated, err := s.db.APITokenByID(credential.OwnerID, token.ID)
		if err != nil {
			writeTokenError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Token data is temporarily unavailable")
			return
		}
		updated.Status = tokenDisplayStatus(updated, time.Now())
		updated.TokenMasked = tokenMasked(updated)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": updated})
		return
	case http.MethodDelete:
		if err := s.db.RevokeLinkedToken(credential.OwnerID, token.ID, "owner_action", time.Now()); err != nil {
			writeTokenError(w, r, http.StatusNotFound, "NOT_FOUND", "Token not found")
			return
		}
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
		s.auditTokenEvent(r, "token.revoked", credential.OwnerID, token.TokenPrefix, "")
		s.setClearSiteData(w, true)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"id": token.ID, "status": "revoked"}})
	default:
		w.Header().Set("Allow", "POST, PATCH, DELETE")
		writeTokenError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed")
	}
}

func (s *Server) handleCreateLinkedTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, err := s.resolveOwnerCredential(r, r.Method != http.MethodHead)
	if err != nil || requirePrimaryCredential(credential) != nil {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	s.refreshOwnerCookie(w, r)
	expiry := r.Form.Get("expiry")
	if expiry == "custom" {
		expiry = r.Form.Get("custom_expiry")
	}
	if err := s.createLinkedToken(w, r, credential.OwnerID, r.Form.Get("name"), r.Form.Get("scope"), expiry, false); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		r = withVisitorFlashMessage(r, visitorFlashMessage{Type: "error", Key: "errors.validation_failed"})
		s.writePublicPageStatus(w, r, http.StatusBadRequest, publicPage{Title: "Owner tokens", PageHeading: "Owner tokens", Breadcrumb: "/server/preferences"})
	}
}

func (s *Server) handleLinkedTokenPageAction(w http.ResponseWriter, r *http.Request) {
	action := chi.URLParam(r, "action")
	if action == "" {
		action = ownerTokenAction(r)
	}
	if (action == "reveal" || action == "rotate") && !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, true)) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, err := s.resolveOwnerCredential(r, true)
	if err != nil || requirePrimaryCredential(credential) != nil {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	s.refreshOwnerCookie(w, r)
	id := chi.URLParam(r, "id")
	if id == "" {
		s.writeRequestError(w, r, http.StatusNotFound, "Token not found")
		return
	}
	token, err := s.db.APITokenByID(credential.OwnerID, id)
	if err != nil || token.Kind != "linked" {
		s.writeRequestError(w, r, http.StatusNotFound, "Token not found")
		return
	}
	flashKey := ""
	switch action {
	case "reveal":
		if !token.ActiveAt(time.Now()) {
			s.writeRequestError(w, r, http.StatusNotFound, "Token not found")
			return
		}
		s.setTokenViewCookie(w, r, token.ID)
		s.auditTokenEvent(r, "token.revealed", credential.OwnerID, token.TokenPrefix, "")
	case "rotate":
		if subtle.ConstantTimeCompare([]byte(r.Form.Get("confirm")), []byte(token.TokenLast4)) != 1 {
			s.setVisitorFlash(w, r, "error", "errors.validation_failed")
			http.Redirect(w, r, "/server/preferences/tokens#token-"+id, http.StatusSeeOther)
			return
		}
		raw, replacement, rotateErr := s.newLinkedToken(credential.OwnerID, token.Name, token.Scope, token.ExpiresAt)
		if rotateErr != nil || s.db.ReplaceAPIToken(token.ID, replacement.TokenHash, replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc, time.Now()) != nil {
			s.writeRequestError(w, r, http.StatusServiceUnavailable, "Token rotation is temporarily unavailable")
			return
		}
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
		_ = raw
		token.TokenPrefix, token.TokenLast4, token.TokenEnc = replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc
		s.setTokenViewCookie(w, r, token.ID)
		s.auditTokenEvent(r, "token.rotated", credential.OwnerID, replacement.TokenPrefix, "")
		flashKey = "web.toast.token_rotated"
	case "update":
		if !validLinkedTokenName(r.Form.Get("name")) {
			s.writeRequestError(w, r, http.StatusBadRequest, "A valid token name is required")
			return
		}
		expiryValue := r.Form.Get("expiry")
		if expiryValue == "custom" {
			expiryValue = r.Form.Get("custom_expiry")
		}
		expires, expiryErr := parseTokenExpiry(expiryValue, time.Now())
		if expiryErr != nil || s.db.UpdateLinkedToken(credential.OwnerID, token.ID, r.Form.Get("name"), expires) != nil {
			s.writeRequestError(w, r, http.StatusBadRequest, "A valid token expiry is required")
			return
		}
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
		flashKey = "web.toast.token_updated"
	case "revoke":
		if s.db.RevokeLinkedToken(credential.OwnerID, token.ID, "owner_action", time.Now()) != nil {
			s.writeRequestError(w, r, http.StatusNotFound, "Token not found")
			return
		}
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
		s.auditTokenEvent(r, "token.revoked", credential.OwnerID, token.TokenPrefix, "")
		s.setClearSiteData(w, true)
		flashKey = "web.toast.token_revoked"
	default:
		s.writeRequestError(w, r, http.StatusNotFound, "Token not found")
		return
	}
	if flashKey != "" {
		s.setVisitorFlash(w, r, "success", flashKey)
	}
	http.Redirect(w, r, "/server/preferences/tokens#token-"+id, http.StatusSeeOther)
}

func tokenMasked(token *database.APIToken) string {
	return "own_..." + token.TokenLast4
}

func linkedTokenResponse(token database.APIToken, now time.Time, raw string) map[string]any {
	token.TokenMasked = tokenMasked(&token)
	token.Status = tokenDisplayStatus(&token, now)
	response := map[string]any{
		"id":           token.ID,
		"name":         token.Name,
		"kind":         token.Kind,
		"scope":        token.Scope,
		"token_masked": token.TokenMasked,
		"created_at":   token.CreatedAt.UTC().Format(time.RFC3339),
		"last_used_at": nil,
		"expires_at":   nil,
		"status":       token.Status,
	}
	if token.LastUsedAt != nil {
		response["last_used_at"] = token.LastUsedAt.UTC().Format(time.RFC3339)
	}
	if token.ExpiresAt != nil {
		response["expires_at"] = token.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if raw != "" {
		response["linked_token"] = raw
	}
	return response
}

func tokenScopeText(lang, scope string) string {
	key := "scope_global"
	switch scope {
	case "read":
		key = "scope_read"
	}
	if scope == "read-write" {
		key = "scope_read_write"
	}
	return tokenPageText(lang, key)
}

func decodeJSONBody(r *http.Request, destination any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("request contains extra JSON data")
	}
	return nil
}

func writeTokenError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	lang := i18n.FromContext(r.Context())
	localized := localizeRequestError(lang, message)
	if localized == message {
		keys := map[string]string{
			"VALIDATION_FAILED":   "errors.validation_failed",
			"CONFLICT":            "errors.validation_failed",
			"NOT_FOUND":           "errors.not_found",
			"UNAUTHORIZED":        "errors.unauthorized",
			"FORBIDDEN":           "errors.unauthorized",
			"METHOD_NOT_ALLOWED":  "errors.method_not_allowed",
			"SERVICE_UNAVAILABLE": "errors.service_unavailable",
		}
		if key := keys[code]; key != "" {
			localized = i18n.T(lang, key, nil)
		}
	}
	respondJSON(w, status, map[string]any{"ok": false, "error": code, "message": localized, "details": map[string]any{}})
}

func (s *Server) handleTokensPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	lang := i18n.FromContext(r.Context())
	credential, err := s.resolveOwnerCredentialWithUsage(r, true, r.Method != http.MethodHead)
	if err != nil || requirePrimaryCredential(credential) != nil {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		if s.tokenCookiePresent(r) {
			s.clearOwnerCookie(w, r)
		}
		csrf := csrfToken(w, r)
		body, renderErr := renderPageTemplate(r, "template/page/tokens_unowned.tmpl", "content", map[string]string{"Lang": lang, "CSRF": csrf})
		if renderErr != nil {
			s.renderFallbackError(w, r, http.StatusInternalServerError)
			return
		}
		s.writePublicPage(w, r, publicPage{Title: tokenPageText(lang, "manage_title"), PageHeading: tokenPageText(lang, "manage_title"), Breadcrumb: "/server/preferences", Lead: tokenPageText(lang, "manage_description"), Body: body})
		return
	}
	if cookie, cookieErr := r.Cookie(ownerTokenCookie); cookieErr == nil {
		s.setOwnerCookie(w, r, cookie.Value)
	}
	tokens, err := s.db.ListAPITokens(credential.OwnerID)
	if err != nil {
		s.writePublicPageStatus(w, r, http.StatusServiceUnavailable, publicPage{Title: tokenPageText(lang, "manage_title"), PageHeading: tokenPageText(lang, "manage_title"), Breadcrumb: "/server/preferences", Paragraphs: []string{tokenPageText(lang, "temporarily_unavailable")}})
		return
	}
	csrf := csrfToken(w, r)
	baseURL := requestBasePath(r)
	viewCard := ""
	if cookie, cookieErr := r.Cookie(tokenViewCookie); cookieErr == nil {
		viewCard = s.verifyTokenViewCookie(cookie.Value)
		s.clearTokenViewCookie(w, r)
	}
	primary := (*database.APIToken)(nil)
	linked := make([]*database.APIToken, 0)
	for i := range tokens {
		if tokens[i].Kind == "primary" {
			primary = &tokens[i]
		}
		if tokens[i].Kind == "linked" {
			linked = append(linked, &tokens[i])
		}
	}
	now := time.Now()
	data := ownerTokensPageData{
		Lang:          lang,
		CSRF:          csrf,
		PrimaryExists: primary != nil,
		LinkedHeading: i18n.Plural(lang, "plurals.linked_tokens", len(linked), nil),
		RevealPrimary: tokenActionTemplateData{Lang: lang, BaseURL: baseURL, CSRF: csrf, Action: "/server/preferences/token/reveal", LabelKey: "reveal", Class: "btn btn-secondary"},
		ForgetBrowser: tokenActionTemplateData{Lang: lang, BaseURL: baseURL, CSRF: csrf, Action: "/server/preferences/token/forget", LabelKey: "confirm_forget", Class: "btn btn-danger"},
	}
	for _, option := range []struct{ Value, Key string }{{"never", "never"}, {"7d", "days_7"}, {"30d", "days_30"}, {"90d", "days_90"}, {"1y", "year_1"}, {"custom", "custom_date"}} {
		data.ExpiryOptions = append(data.ExpiryOptions, preferenceOption{Value: option.Value, Label: tokenPageText(lang, option.Key)})
	}
	last4 := ""
	if primary != nil {
		last4 = primary.TokenLast4
		data.PrimaryMasked = "own_••••••••••••••••••••••••" + primary.TokenLast4
		data.RotateConfirm = tokenPageText(lang, "confirm_primary_rotation", map[string]any{"last4": primary.TokenLast4})
		if viewCard == "primary" {
			if raw, decryptErr := s.decryptToken(primary.TokenEnc); decryptErr == nil {
				data.PrimaryRaw = raw
			}
		}
	}
	data.RevokePrimaryDescription = tokenPageText(lang, "revoke_primary_description", map[string]any{"tokens": len(linked), "resources": 0})
	data.RevokePrimaryConfirm = tokenPageText(lang, "confirm_primary_revoke", map[string]any{"last4": last4})
	for _, token := range linked {
		token.Status = tokenDisplayStatus(token, now)
		item := ownerTokenTemplateItem{
			ID:         token.ID,
			Name:       token.Name,
			Badge:      tokenBadgeVariant(token.Status),
			StatusText: tokenPageText(lang, "status_"+token.Status),
			ScopeText:  tokenScopeText(lang, token.Scope),
			Masked:     "own_••••••••••••••••••••••••" + token.TokenLast4,
			Created:    token.CreatedAt.UTC().Format(time.RFC3339),
			LastUsed:   tokenTime(token.LastUsedAt, lang),
			Expires:    tokenTime(token.ExpiresAt, lang),
			Reveal:     tokenActionTemplateData{Lang: lang, BaseURL: baseURL, CSRF: csrf, Action: "/server/preferences/tokens/" + token.ID + "/reveal", LabelKey: "reveal", Class: "btn btn-secondary"},
			Rotate:     tokenActionTemplateData{Lang: lang, BaseURL: baseURL, CSRF: csrf, Action: "/server/preferences/tokens/" + token.ID + "/rotate", LabelKey: "rotate", Confirm: tokenPageText(lang, "confirm_last4", map[string]any{"last4": token.TokenLast4}), Class: "btn btn-secondary"},
			Revoke:     tokenActionTemplateData{Lang: lang, BaseURL: baseURL, CSRF: csrf, Action: "/server/preferences/tokens/" + token.ID + "/revoke", LabelKey: "confirm_revoke", Class: "btn btn-danger"},
		}
		if viewCard == token.ID {
			if raw, decryptErr := s.decryptToken(token.TokenEnc); decryptErr == nil {
				item.Raw = raw
			}
		}
		data.Linked = append(data.Linked, item)
	}
	body, renderErr := renderPageTemplate(r, "template/page/tokens_manage.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: tokenPageText(lang, "manage_title"), PageHeading: tokenPageText(lang, "manage_title"), Breadcrumb: "/server/preferences", Lead: tokenPageText(lang, "manage_description"), Body: body})
}

func tokenPageText(lang, key string, values ...map[string]any) string {
	var placeholders map[string]any
	if len(values) > 0 {
		placeholders = values[0]
	}
	return i18n.T(lang, "tokens."+key, placeholders)
}

func tokenDisplayStatus(token *database.APIToken, now time.Time) string {
	if token.RevokedAt != nil {
		return "revoked"
	}
	if token.ExpiresAt != nil && !token.ExpiresAt.After(now) {
		return "expired"
	}
	return "active"
}

func tokenBadgeVariant(status string) string {
	switch status {
	case "active":
		return "ok"
	case "expired":
		return "warning"
	case "revoked":
		return "neutral"
	default:
		return "neutral"
	}
}

func tokenTime(value *time.Time, lang string) string {
	if value == nil {
		return tokenPageText(lang, "never")
	}
	return value.UTC().Format(time.RFC3339)
}

func (s *Server) verifyFormCSRF(r *http.Request) bool {
	if csrfRequestBypassed(r, s.configSnapshot()) {
		return true
	}
	if err := r.ParseForm(); err != nil {
		return false
	}
	cookie, err := r.Cookie("csrf_token")
	submitted := r.Header.Get("X-CSRF-Token")
	if submitted == "" {
		submitted = r.Form.Get("csrf_token")
	}
	return err == nil && validCSRFValues(cookie.Value, submitted, csrfOwnerToken(r), time.Now())
}

func (s *Server) handleCreatePrimaryTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimit(w, r) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, authErr := s.resolveOwnerCredential(r, true)
	if authErr != nil && s.writeAuthRateLimitError(w, r, authErr) {
		return
	}
	if authErr == nil && credential != nil {
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	ownerID, raw, token, err := s.issueOwner()
	if err != nil {
		s.writeRequestError(w, r, http.StatusServiceUnavailable, "Token issuance is temporarily unavailable")
		return
	}
	s.setOwnerCookie(w, r, raw)
	s.setTokenViewCookie(w, r, "primary")
	s.auditTokenEvent(r, "token.created", ownerID, token.TokenPrefix, "issue")
	s.setVisitorFlash(w, r, "success", "web.toast.token_created")
	http.Redirect(w, r, "/server/preferences/tokens#primary", http.StatusSeeOther)
}

func (s *Server) handleRestorePrimaryTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimit(w, r) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	raw := strings.TrimSpace(r.Form.Get("token"))
	if len(raw) < 36 || len(raw) > 64 || !strings.HasPrefix(raw, "own_") {
		if err := s.recordFailedAuthentication(r, raw); err != nil && s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	token, err := s.lookupOwnerToken(r.Context(), tokenHash(raw))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "errors.service_unavailable")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || !token.ActiveAt(time.Now()) {
		if rateLimitErr := s.recordFailedAuthentication(r, raw); rateLimitErr != nil && s.writeAuthRateLimitError(w, r, rateLimitErr) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	if token.Kind != "primary" {
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	if savedCookie, cookieErr := r.Cookie(ownerTokenCookie); cookieErr == nil && strings.HasPrefix(savedCookie.Value, "own_") {
		saved, lookupErr := s.lookupOwnerToken(r.Context(), tokenHash(savedCookie.Value))
		switch {
		case lookupErr == nil && saved.ActiveAt(time.Now()) && saved.Kind == "primary" && saved.OwnerID == token.OwnerID:
			s.setOwnerCookie(w, r, raw)
			http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
			return
		case lookupErr == nil && saved.ActiveAt(time.Now()) && saved.Kind == "primary":
			cfg := s.configSnapshot()
			merged, mergeErr := s.db.MergeOwnersWithAudit(r.Context(), saved.OwnerID, token.OwnerID, token.TokenHash, auditNetworkActorIP(cfg.Compliance.PCIDSS, requestIP(r.RemoteAddr)), r.UserAgent(), cfg.Server.Tokens.MaxLinked, time.Now().UTC())
			if errors.Is(mergeErr, database.ErrOwnerMergeLinkedTokenLimit) {
				message := i18n.T(i18n.FromContext(r.Context()), "tokens.merge_limit", map[string]any{
					"count": merged.ActiveLinkedTokens, "limit": cfg.Server.Tokens.MaxLinked,
				})
				s.setVisitorFlashText(w, r, "error", message)
				http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
				return
			}
			if mergeErr != nil {
				s.setVisitorFlashText(w, r, "error", i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil))
				http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
				return
			}
			for _, hash := range merged.MovedTokenHashes {
				s.invalidateOwnerTokenCache(r.Context(), hash)
			}
			if err := s.db.FlushAuditOutbox(r.Context()); err != nil {
				log.Printf("token merge audit event remains pending")
			}
			s.setOwnerCookie(w, r, raw)
			s.setVisitorFlashText(w, r, "success", i18n.T(i18n.FromContext(r.Context()), "tokens.merge_success", map[string]any{
				"count": merged.ResourcesMoved,
			}))
			http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
			return
		case lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows):
			writeRequestLimitError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "errors.service_unavailable")
			return
		}
	}
	s.setOwnerCookie(w, r, raw)
	s.auditTokenEvent(r, "token.restored", token.OwnerID, token.TokenPrefix, "")
	http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
}

func (s *Server) handleForgetOwnerTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	s.clearOwnerCookie(w, r)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
}

func (s *Server) handleRevealPrimaryTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, true)) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, err := s.resolveOwnerCredential(r, true)
	if err != nil || requirePrimaryCredential(credential) != nil {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	s.refreshOwnerCookie(w, r)
	s.setTokenViewCookie(w, r, "primary")
	s.auditTokenEvent(r, "token.revealed", credential.OwnerID, credential.Token.TokenPrefix, "")
	http.Redirect(w, r, "/server/preferences/tokens#primary", http.StatusSeeOther)
}

func (s *Server) handleRotatePrimaryTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimitForOwner(w, r, s.strictOwnerID(r, true)) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, err := s.resolveOwnerCredential(r, true)
	if err != nil || requirePrimaryCredential(credential) != nil {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Form.Get("confirm")), []byte(credential.Token.TokenLast4)) != 1 {
		s.setVisitorFlash(w, r, "error", "errors.validation_failed")
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	raw, replacement, err := s.newPrimaryToken(credential.OwnerID)
	if err != nil || s.db.ReplaceAPIToken(credential.Token.ID, replacement.TokenHash, replacement.TokenPrefix, replacement.TokenLast4, replacement.TokenEnc, time.Now()) != nil {
		s.setVisitorFlash(w, r, "error", "web.error.token_rotation_unavailable")
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	s.invalidateOwnerTokenCache(r.Context(), credential.Token.TokenHash)
	s.setOwnerCookie(w, r, raw)
	s.setTokenViewCookie(w, r, "primary")
	s.auditTokenEvent(r, "token.rotated", credential.OwnerID, replacement.TokenPrefix, "")
	s.setVisitorFlash(w, r, "success", "web.toast.token_rotated")
	http.Redirect(w, r, "/server/preferences/tokens#primary", http.StatusSeeOther)
}

func (s *Server) handleRevokePrimaryTokenPage(w http.ResponseWriter, r *http.Request) {
	if !s.enforceStrictRateLimit(w, r) {
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	credential, err := s.resolveOwnerCredential(r, true)
	if err != nil || requirePrimaryCredential(credential) != nil || subtle.ConstantTimeCompare([]byte(r.Form.Get("confirm")), []byte(credential.Token.TokenLast4)) != 1 {
		if s.writeAuthRateLimitError(w, r, err) {
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	tokens, resources, countErr := s.db.CountOwnerTokens(credential.OwnerID)
	if countErr != nil {
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	ownerTokens, listErr := s.db.ListAPITokens(credential.OwnerID)
	if listErr != nil {
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	if err := s.db.DeleteOwner(credential.OwnerID); err != nil {
		http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
		return
	}
	for _, token := range ownerTokens {
		s.invalidateOwnerTokenCache(r.Context(), token.TokenHash)
	}
	s.auditOwnerRevoke(r, credential.OwnerID, credential.Token.TokenPrefix, "web", tokens, resources)
	s.clearOwnerCookie(w, r)
	s.setClearSiteData(w, true)
	s.setVisitorFlash(w, r, "success", "web.toast.token_revoked")
	http.Redirect(w, r, "/server/preferences/tokens", http.StatusSeeOther)
}
