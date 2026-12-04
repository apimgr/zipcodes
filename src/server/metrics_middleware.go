package server

import (
	"net/http"
	"time"

	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/go-chi/chi/v5"
)

type metricResponseWriter struct {
	http.ResponseWriter
	status int
	size   int
}

func (w *metricResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *metricResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(body)
	w.size += n
	return n, err
}

func (s *Server) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.configSnapshot().Server.Metrics.Enabled {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		response := &metricResponseWriter{ResponseWriter: w}
		defer func() {
			status := response.status
			if status == 0 {
				status = http.StatusOK
			}
			requestSize := 0
			if r.ContentLength > 0 {
				requestSize = int(r.ContentLength)
			}
			elapsed := time.Since(start)
			path := "unmatched"
			if routeContext := chi.RouteContext(r.Context()); routeContext != nil && routeContext.RoutePattern() != "" {
				path = routeContext.RoutePattern()
			}
			metrics.ObserveHTTP(r.Method, path, status, requestSize, response.size, elapsed)
			metrics.RecordHTTPLog(r.Method, path, status, elapsed, s.configSnapshot().Server.Metrics.Loki.MaxEntries)
		}()
		next.ServeHTTP(response, r)
	})
}
