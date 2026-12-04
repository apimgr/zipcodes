package metrics

import (
	"context"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestConfigureHTTPHistogramBucketsUsesConfiguredRanges(t *testing.T) {
	defaultDuration := []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	defaultSize := []float64{100, 1000, 10000, 100000, 1000000, 10000000}
	t.Cleanup(func() {
		if err := ConfigureHTTPHistogramBuckets(defaultDuration, defaultSize); err != nil {
			t.Errorf("restore default histogram buckets: %v", err)
		}
	})
	if err := ConfigureHTTPHistogramBuckets([]float64{0.25, 1.5}, []float64{64, 512}); err != nil {
		t.Fatal(err)
	}
	ObserveHTTP("GET", "/bucket-test", 200, 128, 256, 500*time.Millisecond)
	families, err := Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var observed []float64
	for _, family := range families {
		if family.GetName() != "zipcodes_http_request_duration_seconds" || len(family.Metric) == 0 {
			continue
		}
		for _, bucket := range family.Metric[0].GetHistogram().Bucket {
			observed = append(observed, bucket.GetUpperBound())
		}
	}
	if len(observed) != 2 || observed[0] != 0.25 || observed[1] != 1.5 {
		t.Fatalf("configured duration buckets = %v", observed)
	}
	if err := ConfigureHTTPHistogramBuckets([]float64{1, 0.5}, []float64{64, 512}); err == nil {
		t.Fatal("non-increasing histogram buckets were accepted")
	}
}

func TestRuntimeSchedulerSystemAndLogMetrics(t *testing.T) {
	Init("test-version", "abc1234", "2026-11-24T00:00:00Z", 33100)
	RefreshRuntime()
	if testutil.ToFloat64(ZipRecords) != 33100 || testutil.ToFloat64(AppInfo.WithLabelValues("test-version", "abc1234", "2026-11-24T00:00:00Z", runtime.Version())) != 1 {
		t.Fatal("application build metrics were not initialized")
	}

	before, _, _ := HTTPStatsSnapshot()
	BeginHTTP()
	if _, _, active := HTTPStatsSnapshot(); active != 1 {
		t.Fatalf("active HTTP request gauge = %d", active)
	}
	ObserveHTTP("GET", "/status/600", 600, 4, 8, time.Millisecond)
	RecordSchedulerTaskStart("coverage-task")
	RecordSchedulerTaskEnd("coverage-task", 250*time.Millisecond, context.DeadlineExceeded)
	EndHTTP()
	after, recent, active := HTTPStatsSnapshot()
	if after != before+1 || recent == 0 || active != 0 {
		t.Fatalf("HTTP stats = total %d, recent %d, active %d", after, recent, active)
	}
	if got := testutil.ToFloat64(HTTPRequests.WithLabelValues("GET", "/status/:id", "500")); got < 1 {
		t.Fatalf("invalid status was not normalized: %v", got)
	}
	if got := testutil.ToFloat64(SchedulerTasks.WithLabelValues("coverage-task", "error")); got < 1 {
		t.Fatalf("scheduler error count = %v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	StartRuntimeCollector(ctx, time.Millisecond)
	StartSystemCollector(ctx, t.TempDir(), time.Millisecond)
	CollectSystem(t.TempDir())
	time.Sleep(5 * time.Millisecond)
	cancel()

	logBuffer.Lock()
	oldEntries := logBuffer.entries
	logBuffer.entries = nil
	logBuffer.Unlock()
	t.Cleanup(func() {
		logBuffer.Lock()
		logBuffer.entries = oldEntries
		logBuffer.Unlock()
	})
	RecordHTTPLog("GET", "/one?secret=value", 200, time.Second, 2)
	RecordHTTPLog("POST", "/two", 201, 2*time.Second, 2)
	RecordHTTPLog("GET", "/three", 404, 3*time.Second, 2)
	entries := LokiEntries(10, 0)
	if len(entries) != 2 || strings.Contains(entries[0].Line, "secret") || !strings.Contains(entries[0].Line, "/two") || !strings.Contains(entries[1].Line, "/three") {
		t.Fatalf("bounded Loki entries = %#v", entries)
	}
	if got := LokiEntries(0, time.Nanosecond); got == nil {
		t.Fatal("empty log query returned nil rather than an empty slice")
	}
}

func TestValidateHistogramBucketsRejectsInvalidRanges(t *testing.T) {
	for _, values := range [][]float64{nil, {0}, {1, 1}, {1, math.NaN()}, {1, math.Inf(1)}} {
		if err := validateBuckets(values); err == nil {
			t.Errorf("invalid buckets %v were accepted", values)
		}
	}
	if err := validateBuckets([]float64{0.1, 1, 10}); err != nil {
		t.Fatalf("valid buckets rejected: %v", err)
	}
}

func TestNormalizePathBoundsMetricCardinality(t *testing.T) {
	for input, want := range map[string]string{
		"/api/v1/zipcodes/90210":                      "/api/v1/zipcodes/:id",
		"/server/preferences/tokens/9/reveal":         "/server/preferences/tokens/:id/reveal",
		"/items/123e4567-e89b-12d3-a456-426614174000": "/items/:id",
	} {
		if got := NormalizePath(input); got != want {
			t.Errorf("NormalizePath(%q) = %q; want %q", input, got, want)
		}
	}
}

func TestNormalizeHTTPMethodBoundsMetricCardinality(t *testing.T) {
	for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS", "HEAD"} {
		if got := NormalizeHTTPMethod(method); got != method {
			t.Errorf("NormalizeHTTPMethod(%q) = %q; want unchanged method", method, got)
		}
	}
	for _, method := range []string{"CONNECT", "X-CUSTOM", "get", "M-" + strings.Repeat("X", 128)} {
		if got := NormalizeHTTPMethod(method); got != "OTHER" {
			t.Errorf("NormalizeHTTPMethod(%q) = %q; want OTHER", method, got)
		}
	}

	path := "/metrics-method-cardinality"
	before := testutil.ToFloat64(HTTPRequests.WithLabelValues("OTHER", path, "200"))
	ObserveHTTP("X-CUSTOM-"+strings.Repeat("M", 128), path, 200, 0, 0, time.Millisecond)
	if got := testutil.ToFloat64(HTTPRequests.WithLabelValues("OTHER", path, "200")); got != before+1 {
		t.Fatalf("bounded extension-method counter = %v, want %v", got, before+1)
	}
}

func TestObserveHTTPExportsLowCardinalityMetrics(t *testing.T) {
	path := "/metrics-test/123"
	ObserveHTTP("GET", path, 200, 12, 34, 25*time.Millisecond)
	if got := testutil.ToFloat64(HTTPRequests.WithLabelValues("GET", "/metrics-test/:id", "200")); got < 1 {
		t.Fatalf("request counter = %v", got)
	}
	if strings.Contains(NormalizePath(path), "123") {
		t.Fatal("numeric ID remained in normalized metrics path")
	}
}
