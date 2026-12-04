package server

import (
	"net/http"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/server/metrics"
)

func (s *Server) requestAdmissionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := s.configSnapshot().Server.Limits.MaxActiveRequests
		if limit < 1 || limit > 65536 {
			limit = config.DefaultConfig().Server.Limits.MaxActiveRequests
		}
		for {
			active := s.activeRequests.Load()
			if active >= int64(limit) {
				w.Header().Set("Retry-After", "1")
				writeRequestLimitError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "errors.service_unavailable")
				return
			}
			if s.activeRequests.CompareAndSwap(active, active+1) {
				metrics.BeginHTTP()
				break
			}
		}
		defer func() {
			s.activeRequests.Add(-1)
			metrics.EndHTTP()
		}()
		next.ServeHTTP(w, r)
	})
}

func requestSizeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.RequestURI) > 8192 {
			writeRequestLimitError(w, r, http.StatusRequestURITooLong, "REQUEST_URI_TOO_LONG", "errors.request_uri_too_long")
			return
		}
		if r.Body != nil {
			maxBodySize, err := config.ParseSize(config.Get().Server.Limits.MaxBodySize)
			if err != nil {
				maxBodySize = 10 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
		}
		next.ServeHTTP(w, r)
	})
}

func writeRequestLimitError(w http.ResponseWriter, r *http.Request, status int, code, messageKey string) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	respondJSON(w, status, map[string]interface{}{
		"ok":      false,
		"error":   code,
		"message": i18n.T(i18n.FromContext(r.Context()), messageKey, nil),
		"details": map[string]interface{}{},
	})
}
