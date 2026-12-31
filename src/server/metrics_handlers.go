package server

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/route"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func (s *Server) registerMetricsRoutes() {
	prometheusHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.refreshMetricsSnapshot()
		promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
	register := func(prefix string, rootAlias bool) {
		s.registerAPIRoute(route.Definition{
			Method: http.MethodGet, Path: prefix,
			Auth: "service", Internal: true, Listed: false,
			Handler: http.HandlerFunc(apiCacheMiddleware(s.metricsEnabledMiddleware(s.metricsAuth("prometheus", prometheusHandler), rootAlias), false).ServeHTTP),
		})
		s.registerAPIRoute(route.Definition{
			Method: http.MethodGet, Path: prefix + "/{service}",
			Auth: "service", Internal: true, Listed: false,
			Handler: http.HandlerFunc(apiCacheMiddleware(s.metricsEnabledMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var handler http.Handler
				service := chi.URLParam(r, "service")
				switch service {
				case "prometheus":
					handler = prometheusHandler
				case "grafana":
					handler = http.HandlerFunc(s.handleGrafanaMetrics)
				case "loki":
					handler = http.HandlerFunc(s.handleLokiMetrics)
				default:
					s.handleNotFound(w, r)
					return
				}
				s.metricsAuth(service, handler).ServeHTTP(w, r)
			}), rootAlias), false).ServeHTTP),
		})
	}
	register("/server/metrics", false)
	register("/api/metrics", false)
	register("/metrics", true)
}

func (s *Server) registerVersionedMetricsRoutes() {
	prometheusHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.refreshMetricsSnapshot()
		promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
	s.registerAPIRoute(route.Definition{
		Method: http.MethodGet, Path: "/api/{api_version}/server/metrics",
		Auth: "service", Internal: true, Listed: false,
		Handler: http.HandlerFunc(s.metricsEnabledMiddleware(s.metricsAuth("prometheus", prometheusHandler), false).ServeHTTP),
	})
	s.registerAPIRoute(route.Definition{
		Method: http.MethodGet, Path: "/api/{api_version}/server/metrics/{service}",
		Auth: "service", Internal: true, Listed: false,
		Handler: http.HandlerFunc(s.metricsEnabledMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			service := chi.URLParam(r, "service")
			var handler http.Handler
			switch service {
			case "prometheus":
				handler = prometheusHandler
			case "grafana":
				handler = http.HandlerFunc(s.handleGrafanaMetrics)
			case "loki":
				handler = http.HandlerFunc(s.handleLokiMetrics)
			default:
				s.handleNotFound(w, r)
				return
			}
			s.metricsAuth(service, handler).ServeHTTP(w, r)
		}), false).ServeHTTP),
	})
}

func (s *Server) metricsEnabledMiddleware(next http.Handler, rootAlias bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		settings := s.configSnapshot().Server.Metrics
		if !settings.Enabled || rootAlias && !settings.RootAlias {
			s.handleNotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) refreshMetricsSnapshot() {
	if s.cacheCounters != nil {
		s.cacheCounters.refreshMetrics()
	}
	stats, err := s.db.GetStats()
	if err != nil {
		metrics.DBErrors.WithLabelValues("select", "other").Inc()
	} else if count, ok := stats["total_zipcodes"].(int); ok {
		metrics.Init(s.version, s.commit, s.buildDate, count)
	}
	metrics.AppUptime.Set(time.Since(s.startedAt).Seconds())
	if s.configSnapshot().Server.Metrics.IncludeRuntime {
		metrics.RefreshRuntime()
	}
	if s.configSnapshot().Server.Metrics.IncludeSystem {
		metrics.CollectSystem(s.dataDir)
	}
	open, inUse := s.db.ConnectionStats()
	metrics.DBConnectionsOpen.Set(float64(open))
	metrics.DBConnectionsInUse.Set(float64(inUse))
	if primary, linked, err := s.db.ActiveAPITokenCounts(time.Now()); err != nil {
		metrics.DBErrors.WithLabelValues("select", "other").Inc()
	} else {
		metrics.OwnerTokensActive.WithLabelValues("primary").Set(float64(primary))
		metrics.OwnerTokensActive.WithLabelValues("linked").Set(float64(linked))
	}
}

func (s *Server) metricsAuth(service string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("token") {
			query := r.URL.Query()
			query.Del("token")
			r.URL.RawQuery = query.Encode()
			metrics.AuthAttempts.WithLabelValues("metrics_"+service, "failed").Inc()
			writeMetricsAuthError(w, http.StatusBadRequest, "BAD_REQUEST", "Use the Authorization bearer header")
			return
		}
		if s.configSnapshot().Server.Metrics.Auth.AllowUnauthenticated {
			metrics.AuthAttempts.WithLabelValues("metrics_"+service, "success").Inc()
			next.ServeHTTP(w, r)
			return
		}
		token := ""
		cfg := s.configSnapshot()
		switch service {
		case "prometheus":
			token = cfg.Secrets.Metrics.Prometheus.Token
			if token == "" {
				token = cfg.Secrets.Server.Metrics.Auth.Tokens.Prometheus
			}
		case "grafana":
			token = cfg.Secrets.Metrics.Grafana.Token
			if token == "" {
				token = cfg.Secrets.Server.Metrics.Auth.Tokens.Grafana
			}
		case "loki":
			token = cfg.Secrets.Metrics.Loki.Token.Pull
			if token == "" {
				token = cfg.Secrets.Server.Metrics.Auth.Tokens.Loki
			}
		}
		if token == "" {
			metrics.AuthAttempts.WithLabelValues("metrics_"+service, "failed").Inc()
			writeMetricsAuthError(w, http.StatusForbidden, "FORBIDDEN", "Metrics access is not configured")
			return
		}
		want := []byte("Bearer " + token)
		got := []byte(r.Header.Get("Authorization"))
		if len(got) != len(want) || subtle.ConstantTimeCompare(got, want) != 1 {
			metrics.AuthAttempts.WithLabelValues("metrics_"+service, "failed").Inc()
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeMetricsAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "A valid bearer token is required")
			return
		}
		metrics.AuthAttempts.WithLabelValues("metrics_"+service, "success").Inc()
		next.ServeHTTP(w, r)
	})
}

func writeMetricsAuthError(w http.ResponseWriter, status int, code, message string) {
	respondJSON(w, status, map[string]any{
		"ok":      false,
		"error":   code,
		"message": message,
		"details": map[string]any{},
	})
}

func (s *Server) handleGrafanaMetrics(w http.ResponseWriter, r *http.Request) {
	panels := []map[string]any{
		grafanaPanel(1, "Request rate", "timeseries", `sum(rate(zipcodes_http_requests_total[5m]))`),
		grafanaPanel(2, "HTTP error rate", "timeseries", `sum(rate(zipcodes_http_requests_total{status=~"5.."}[5m]))`),
		grafanaPanel(3, "Request latency", "timeseries", `histogram_quantile(0.95, sum by (le) (rate(zipcodes_http_request_duration_seconds_bucket[5m])))`),
		grafanaPanel(4, "Active requests", "stat", `zipcodes_http_active_requests`),
		grafanaPanel(5, "Database connections", "timeseries", `zipcodes_db_connections_open`),
		grafanaPanel(6, "Database query rate", "timeseries", `sum(rate(zipcodes_db_queries_total[5m]))`),
		grafanaPanel(7, "Scheduler runs", "timeseries", `sum by (task, status) (rate(zipcodes_scheduler_tasks_total[5m]))`),
		grafanaPanel(8, "System memory", "timeseries", `zipcodes_system_memory_usage_percent`),
		grafanaPanel(9, "ZIP records", "stat", `zipcodes_records_total`),
		grafanaPanel(10, "Application uptime", "stat", `zipcodes_app_uptime_seconds`),
		grafanaPanel(11, "Rate-limit cache hit/miss rate", "timeseries", `sum(rate(zipcodes_cache_hits_total{cache="rate_limit"}[5m])) + sum(rate(zipcodes_cache_misses_total{cache="rate_limit"}[5m]))`),
		grafanaPanel(12, "Rate-limit cache entries", "timeseries", `zipcodes_cache_size{cache="rate_limit"}`),
		grafanaPanel(13, "Rate-limit cache bytes", "timeseries", `zipcodes_cache_bytes{cache="rate_limit"}`),
		grafanaPanel(14, "Rate-limit cache expirations", "timeseries", `sum(rate(zipcodes_cache_evictions_total{cache="rate_limit"}[5m]))`),
	}
	dashboard := map[string]any{
		"annotations": map[string]any{"list": []any{}}, "editable": true,
		"panels": panels, "refresh": "30s", "schemaVersion": 42,
		"templating": map[string]any{"list": []any{map[string]any{"name": "DS_PROMETHEUS", "label": "Prometheus datasource", "type": "datasource", "query": "prometheus", "current": map[string]any{"text": "Prometheus", "value": "Prometheus"}}}},
		"title":      "Zipcodes Metrics", "uid": "zipcodes-metrics", "version": 1,
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := encodeMetricsJSON(w, dashboard); err != nil {
		log.Printf("WARN could not write Grafana metrics response")
	}
}

func grafanaPanel(id int, title, panelType, expression string) map[string]any {
	return map[string]any{
		"id": id, "title": title, "type": panelType,
		"datasource": map[string]string{"type": "prometheus", "uid": "${DS_PROMETHEUS}"},
		"targets":    []any{map[string]any{"refId": "A", "expr": expression}},
		"gridPos":    map[string]int{"h": 8, "w": 12, "x": (id - 1) % 2 * 12, "y": ((id - 1) / 2) * 8},
	}
}

func (s *Server) handleLokiMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := encodeMetricsJSON(w, logging.RemoteLokiStatus()); err != nil {
		log.Printf("WARN could not write Loki metrics response")
	}
}

func encodeMetricsJSON(w http.ResponseWriter, value any) error {
	return json.NewEncoder(w).Encode(value)
}
