package server

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/go-chi/chi/v5/middleware"
)

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := resolveRequestID(r)
		ctx := context.WithValue(r.Context(), middleware.RequestIDKey, requestID)
		w.Header().Set("X-Request-ID", requestID)
		w.Header().Set("X-Build", s.version+"-"+s.commit)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) pathSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := r.URL.Path
		rawPath := r.URL.RawPath
		if rawPath == "" {
			rawPath = original
		}
		if strings.Contains(original, "..") || strings.Contains(rawPath, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") {
			s.pathFailureHandler().ServeHTTP(w, r)
			return
		}

		cleaned := path.Clean(original)
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		if original != "/" && strings.HasSuffix(original, "/") && !strings.HasSuffix(cleaned, "/") {
			cleaned += "/"
		}
		if cleaned != original {
			r.URL.Path = cleaned
			r.URL.RawPath = ""
		} else if r.URL.RawPath != "" {
			decoded, err := url.PathUnescape(r.URL.RawPath)
			if err != nil || decoded != r.URL.Path {
				r.URL.RawPath = ""
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) pathFailureHandler() http.Handler {
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := i18n.T(i18n.FromContext(r.Context()), "errors.bad_request", nil)
		s.writeRequestError(w, r, http.StatusBadRequest, message)
	})
	cfg := s.configSnapshot()
	handler = i18n.LanguageContextMiddlewareWithConfig(handler, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.AvailableLanguages)
	handler = s.apiTextNegotiationMiddleware(handler)
	handler = s.torResponsePrivacyMiddleware(handler)
	handler = s.metricsMiddleware(handler)
	handler = s.securityHeadersMiddleware(handler)
	handler = s.corsMiddleware(handler)
	handler = accessLogMiddleware(handler)
	handler = s.healthStatsMiddleware(handler)
	handler = s.recoverMiddleware(handler)
	handler = headOnlyMiddleware(handler)
	return handler
}

func trailingSlashRedirectMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := r.URL.Path
		if original != "/" && strings.HasSuffix(original, "/") {
			r.URL.Path = strings.TrimRight(original, "/")
			r.URL.RawPath = ""
			http.Redirect(w, r, r.URL.RequestURI(), http.StatusMovedPermanently)
			return
		}
		next.ServeHTTP(w, r)
	})
}
