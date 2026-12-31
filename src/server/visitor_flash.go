package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"unicode/utf8"
)

const visitorFlashCookie = "zipcodes_visitor_flash"

type visitorFlashMessage struct {
	Type string
	Key  string
	Text string
}

type visitorFlashContextKey struct{}

var visitorFlashKeys = map[string]struct{}{
	"errors.validation_failed":             {},
	"web.error.token_rotation_unavailable": {},
	"web.toast.preferences_saved":          {},
	"web.toast.preferences_reset":          {},
	"web.toast.preferences_imported":       {},
	"web.toast.token_created":              {},
	"web.toast.token_updated":              {},
	"web.toast.token_revoked":              {},
	"web.toast.token_rotated":              {},
	"preferences.consent_required":         {},
}

func withVisitorFlashMessage(r *http.Request, message visitorFlashMessage) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), visitorFlashContextKey{}, message))
}

func (s *Server) setVisitorFlash(w http.ResponseWriter, r *http.Request, kind, key string) {
	if privacySignalsForRequest(r).OptOut() || !validVisitorFlashType(kind) {
		return
	}
	if _, allowed := visitorFlashKeys[key]; !allowed {
		return
	}
	value := s.signTokenViewCookie("flash:" + kind + ":" + key)
	if value == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: visitorFlashCookie, Value: value, Path: "/", MaxAge: 120,
		Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) setVisitorFlashText(w http.ResponseWriter, r *http.Request, kind, text string) {
	if privacySignalsForRequest(r).OptOut() || !validVisitorFlashType(kind) || text == "" || len(text) > 512 || !utf8.ValidString(text) {
		return
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(text))
	value := s.signTokenViewCookie("flash-text:" + kind + ":" + encoded)
	if value == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: visitorFlashCookie, Value: value, Path: "/", MaxAge: 120,
		Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) visitorFlashMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if privacySignalsForRequest(r).OptOut() {
			if _, err := r.Cookie(visitorFlashCookie); err == nil {
				http.SetCookie(w, &http.Cookie{Name: visitorFlashCookie, Value: "", Path: "/", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			}
			next.ServeHTTP(w, r)
			return
		}
		if !visitorFlashNavigation(r) {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(visitorFlashCookie)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		message := s.parseVisitorFlash(cookie.Value)
		http.SetCookie(w, &http.Cookie{
			Name: visitorFlashCookie, Value: "", Path: "/", MaxAge: -1,
			Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode,
		})
		if message == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ctx := context.WithValue(r.Context(), visitorFlashContextKey{}, *message)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) parseVisitorFlash(value string) *visitorFlashMessage {
	payload := s.verifyTokenViewCookie(value)
	if strings.HasPrefix(payload, "flash-text:") {
		parts := strings.SplitN(payload, ":", 3)
		if len(parts) != 3 || !validVisitorFlashType(parts[1]) {
			return nil
		}
		text, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil || len(text) == 0 || len(text) > 512 || !utf8.Valid(text) {
			return nil
		}
		return &visitorFlashMessage{Type: parts[1], Text: string(text)}
	}
	parts := strings.Split(payload, ":")
	if len(parts) != 3 || parts[0] != "flash" || !validVisitorFlashType(parts[1]) {
		return nil
	}
	if _, allowed := visitorFlashKeys[parts[2]]; !allowed {
		return nil
	}
	return &visitorFlashMessage{Type: parts[1], Key: parts[2]}
}

func visitorFlashNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/static/") {
		return false
	}
	if destination := r.Header.Get("Sec-Fetch-Dest"); destination != "" && destination != "document" {
		return false
	}
	accept := r.Header.Get("Accept")
	return accept == "" || strings.Contains(accept, "text/html")
}

func validVisitorFlashType(kind string) bool {
	switch kind {
	case "success", "info", "warning", "error":
		return true
	default:
		return false
	}
}
