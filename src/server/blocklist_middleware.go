package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const blocklistBodyLimit = 1 << 20

func (s *Server) blocklistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestIsAllowlisted(r) {
			next.ServeHTTP(w, r)
			return
		}
		s.configMu.RLock()
		manager := s.blocklists
		s.configMu.RUnlock()
		if manager == nil || !manager.Settings().Enabled {
			next.ServeHTTP(w, r)
			return
		}
		clientIP := requestClientIP(r)
		var matches []string
		if ip := net.ParseIP(clientIP); ip != nil && isPublicCountryAddress(ip) {
			matches = append(matches, manager.MatchIP(clientIP)...)
		}
		matches = append(matches, manager.MatchRequest(r, requestBlocklistTargets(r)...)...)
		if len(matches) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		settings := manager.Settings()
		if settings.LogBlocked {
			log.Printf("WARN blocklist denied request source=%s path=%s lists=%s", clientIP, r.URL.Path, strings.Join(matches, ","))
		}
		if s.db != nil {
			warnSecurityAuditFailure("blocklist denial", s.db.RecordAuditEventFromSourceWithUserAgent("security", "security.blocklist_blocked", auditRequestSource(r), s.auditClientIP(r), r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"sources": matches}, false))
		}
		if settings.Action == "drop" {
			if hijacker, ok := w.(http.Hijacker); ok {
				connection, _, err := hijacker.Hijack()
				if err == nil {
					_ = connection.Close()
					return
				}
			}
			return
		}
		message := strings.TrimSpace(settings.RejectMessage)
		if message == "" {
			message = "Request blocked by security policy."
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			respondJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "FORBIDDEN", "message": message})
			return
		}
		s.writePublicPageStatus(w, r, http.StatusForbidden, publicPage{Title: "Request blocked", PageHeading: "Request blocked", Lead: message})
	})
}

func requestBlocklistTargets(r *http.Request) []string {
	if r == nil || r.Body == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, blocklistBodyLimit+1))
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
	if err != nil || len(body) > blocklistBodyLimit {
		return nil
	}
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/x-www-form-urlencoded") {
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return nil
		}
		var targets []string
		for key, entries := range values {
			if strings.Contains(strings.ToLower(key), "email") || strings.Contains(strings.ToLower(key), "url") || strings.Contains(strings.ToLower(key), "link") {
				targets = append(targets, entries...)
			}
		}
		return targets
	}
	if strings.Contains(contentType, "multipart/form-data") {
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
			return nil
		}
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var targets []string
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				return targets
			}
			if err != nil {
				return nil
			}
			name := part.FormName()
			if part.FileName() == "" && isBlocklistTargetField(name) {
				value, readErr := io.ReadAll(io.LimitReader(part, blocklistBodyLimit+1))
				if readErr != nil || len(value) > blocklistBodyLimit {
					_ = part.Close()
					return nil
				}
				targets = append(targets, string(value))
			}
			if err := part.Close(); err != nil {
				return nil
			}
		}
	}
	if strings.Contains(contentType, "application/json") {
		var payload map[string]any
		if json.Unmarshal(body, &payload) != nil {
			return nil
		}
		return collectBlocklistJSONTargets(payload)
	}
	return nil
}

func isBlocklistTargetField(name string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "email") || strings.Contains(name, "url") || strings.Contains(name, "link")
}

func collectBlocklistJSONTargets(value any) []string {
	var targets []string
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			lower := strings.ToLower(key)
			if text, ok := child.(string); ok && (strings.Contains(lower, "email") || strings.Contains(lower, "url") || strings.Contains(lower, "link")) {
				targets = append(targets, text)
			} else {
				targets = append(targets, collectBlocklistJSONTargets(child)...)
			}
		}
	case []any:
		for _, child := range typed {
			targets = append(targets, collectBlocklistJSONTargets(child)...)
		}
	}
	return targets
}
