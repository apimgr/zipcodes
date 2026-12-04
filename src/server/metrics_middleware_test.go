package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetricsMiddlewareUsesMatchedRoutePattern(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Metrics.Enabled = true
	server := &Server{config: cfg}
	router := chi.NewRouter()
	router.Use(server.metricsMiddleware)
	router.Get("/metrics-middleware-regression/{itemID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	const metricPath = "/metrics-middleware-regression/{itemID}"
	before := testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues("GET", metricPath, "204"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics-middleware-regression/90210", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("route response status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if got := testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues("GET", metricPath, "204")); got != before+1 {
		t.Fatalf("matched-route request count = %v, want %v", got, before+1)
	}
}
