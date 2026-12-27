package server

import (
	"net/http"
	"path"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/go-chi/chi/v5"
)

func (s *Server) secFetchValidationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isFrontendRequestRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		cfg := s.configSnapshot()
		if cfg.Web.Headers.SecFetchValidation && isWriteMethod(r.Method) && !hasBearerAuthorization(r.Header.Get("Authorization")) && !csrfPathExempt(r.URL.Path, cfg) && strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
			s.writeRequestError(w, r, http.StatusForbidden, "Cross-site request rejected")
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && isFrameDestination(r.Header.Get("Sec-Fetch-Dest")) && cspDisallowsFraming(w.Header().Get("Content-Security-Policy")) {
			s.writeRequestError(w, r, http.StatusForbidden, "Framed request rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isFrontendRequestRoute(r *http.Request) bool {
	if r == nil || r.URL == nil || r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" || r.URL.Path == "/healthz" {
		return false
	}
	return s.router.Match(chi.NewRouteContext(), r.Method, r.URL.Path)
}

func csrfPathExempt(requestPath string, cfg *config.ServerConfig) bool {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	for _, pattern := range cfg.Web.CSRF.ExemptPaths {
		if matched, err := path.Match(pattern, requestPath); err == nil && matched {
			return true
		}
	}
	return false
}

func isFrameDestination(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "frame", "iframe":
		return true
	default:
		return false
	}
}

func cspDisallowsFraming(policy string) bool {
	for _, directive := range strings.Split(policy, ";") {
		fields := strings.Fields(strings.TrimSpace(directive))
		if len(fields) == 2 && strings.EqualFold(fields[0], "frame-ancestors") && fields[1] == "'none'" {
			return true
		}
	}
	return false
}
