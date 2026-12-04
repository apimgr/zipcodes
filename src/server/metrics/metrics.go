package metrics

import (
	"context"
	"errors"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var Registry = prometheus.NewRegistry()

var factory = promauto.With(Registry)

var (
	HTTPRequests          = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_http_requests_total", Help: "Total HTTP requests."}, []string{"method", "path", "status"})
	HTTPRequestDuration   = factory.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_request_duration_seconds", Help: "HTTP request duration in seconds.", Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}}, []string{"method", "path"})
	HTTPRequestSize       = factory.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_request_size_bytes", Help: "HTTP request body size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"})
	HTTPResponseSize      = factory.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_response_size_bytes", Help: "HTTP response body size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"})
	HTTPActiveRequests    = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_http_active_requests", Help: "Number of requests currently being processed."})
	AppInfo               = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_app_info", Help: "Application build information."}, []string{"version", "commit", "build_date", "go_version"})
	AppUptime             = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_app_uptime_seconds", Help: "Application uptime in seconds."})
	AppStartTimestamp     = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_app_start_timestamp", Help: "Unix timestamp when the application started."})
	AuthAttempts          = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_auth_attempts_total", Help: "Authentication attempts."}, []string{"method", "status"})
	ContactBlocked        = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_contact_blocked_total", Help: "Contact form submissions blocked by anti-spam rules."}, []string{"reason"})
	CacheHits             = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_cache_hits_total", Help: "Total cache hits."}, []string{"cache"})
	CacheMisses           = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_cache_misses_total", Help: "Total cache misses."}, []string{"cache"})
	CacheEvictions        = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_cache_evictions_total", Help: "Cache entries removed after TTL expiration or detected Redis memory eviction."}, []string{"cache"})
	CacheSize             = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_cache_size", Help: "Current number of cache entries."}, []string{"cache"})
	CacheBytes            = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_cache_bytes", Help: "Logical bytes stored in the cache, including keys, field names, and values."}, []string{"cache"})
	CacheReconcileErrors  = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_cache_reconciliation_errors", Help: "Whether the latest cache reconciliation completed within its work bound."}, []string{"cache"})
	OwnerTokensActive     = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_owner_tokens_active", Help: "Active owner tokens."}, []string{"kind"})
	DBQueries             = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_db_queries_total", Help: "Database queries."}, []string{"operation", "table"})
	DBQueryDuration       = factory.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_db_query_duration_seconds", Help: "Database query duration in seconds.", Buckets: []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1}}, []string{"operation", "table"})
	DBConnectionsOpen     = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_db_connections_open", Help: "Open database connections."})
	DBConnectionsInUse    = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_db_connections_in_use", Help: "Database connections in use."})
	DBErrors              = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_db_errors_total", Help: "Database errors."}, []string{"operation", "error_type"})
	DBBusy                = factory.NewCounter(prometheus.CounterOpts{Name: "zipcodes_db_busy_total", Help: "SQLite writes retried after a busy or locked error."})
	DBWriteWait           = factory.NewHistogram(prometheus.HistogramOpts{Name: "zipcodes_db_write_wait_seconds", Help: "Time a SQLite write waited for the write handle.", Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}})
	SchedulerTasks        = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_scheduler_tasks_total", Help: "Scheduled task executions."}, []string{"task", "status"})
	SchedulerTaskDuration = factory.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_scheduler_task_duration_seconds", Help: "Scheduled task duration in seconds.", Buckets: []float64{0.1, 0.5, 1, 5, 10, 30, 60, 300, 600}}, []string{"task"})
	SchedulerTasksRunning = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_scheduler_tasks_running", Help: "Scheduled task instances currently running."}, []string{"task"})
	SchedulerLastRun      = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_scheduler_last_run_timestamp", Help: "Unix timestamp of the most recent scheduled task run."}, []string{"task"})
	RateLimitRequests     = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_ratelimit_requests_total", Help: "Rate-limiter request outcomes."}, []string{"limit", "status"})
	RateLimitBlocked      = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_ratelimit_blocked_total", Help: "Requests blocked by a rate limiter."}, []string{"limit"})
	LogSinkDropped        = factory.NewCounterVec(prometheus.CounterOpts{Name: "zipcodes_log_sink_dropped_total", Help: "Remote log events dropped because a bounded sink queue was full."}, []string{"sink", "kind"})
	GoGoroutines          = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_go_goroutines", Help: "Current number of goroutines."})
	GoMemAlloc            = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_go_mem_alloc_bytes", Help: "Bytes allocated and in use on the heap."})
	GoMemSys              = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_go_mem_sys_bytes", Help: "Bytes obtained from the operating system."})
	GoGCRuns              = factory.NewCounter(prometheus.CounterOpts{Name: "zipcodes_go_gc_runs_total", Help: "Total garbage collection cycles."})
	GoGCPause             = factory.NewCounter(prometheus.CounterOpts{Name: "zipcodes_go_gc_pause_total_seconds", Help: "Total time spent in garbage collection pauses."})
	SystemCPU             = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_system_cpu_usage_percent", Help: "Current system CPU usage percentage."})
	SystemMemoryUsage     = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_system_memory_usage_percent", Help: "Current system memory usage percentage."})
	SystemMemoryUsed      = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_system_memory_used_bytes", Help: "System memory currently used."})
	SystemMemoryTotal     = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_system_memory_total_bytes", Help: "Total system memory."})
	SystemDiskUsage       = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_system_disk_usage_percent", Help: "Disk usage percentage."}, []string{"path"})
	SystemDiskUsed        = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_system_disk_used_bytes", Help: "Disk space used."}, []string{"path"})
	SystemDiskTotal       = factory.NewGaugeVec(prometheus.GaugeOpts{Name: "zipcodes_system_disk_total_bytes", Help: "Total disk space."}, []string{"path"})
	ZipRecords            = factory.NewGauge(prometheus.GaugeOpts{Name: "zipcodes_records_total", Help: "Number of ZIP code records available."})
)

var (
	startTime   = time.Now()
	httpTotal   atomic.Uint64
	httpActive  atomic.Int64
	historyMu   sync.Mutex
	histogramMu sync.RWMutex
	history     [24 * 60]requestBucket
	gcMu        sync.Mutex
	lastGC      uint32
	lastPause   uint64
)

type requestBucket struct {
	minute int64
	count  uint64
}

// ConfigureHTTPHistogramBuckets applies the operator-configured HTTP bucket ranges.
func ConfigureHTTPHistogramBuckets(duration, size []float64) error {
	if err := validateBuckets(duration); err != nil {
		return err
	}
	if err := validateBuckets(size); err != nil {
		return err
	}
	durationHistogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_request_duration_seconds", Help: "HTTP request duration in seconds.", Buckets: append([]float64(nil), duration...)}, []string{"method", "path"})
	requestSizeHistogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_request_size_bytes", Help: "HTTP request body size in bytes.", Buckets: append([]float64(nil), size...)}, []string{"method", "path"})
	responseSizeHistogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "zipcodes_http_response_size_bytes", Help: "HTTP response body size in bytes.", Buckets: append([]float64(nil), size...)}, []string{"method", "path"})
	histogramMu.Lock()
	defer histogramMu.Unlock()
	oldDuration, oldRequestSize, oldResponseSize := HTTPRequestDuration, HTTPRequestSize, HTTPResponseSize
	Registry.Unregister(oldDuration)
	Registry.Unregister(oldRequestSize)
	Registry.Unregister(oldResponseSize)
	if err := Registry.Register(durationHistogram); err != nil {
		_ = Registry.Register(oldDuration)
		_ = Registry.Register(oldRequestSize)
		_ = Registry.Register(oldResponseSize)
		return err
	}
	if err := Registry.Register(requestSizeHistogram); err != nil {
		Registry.Unregister(durationHistogram)
		_ = Registry.Register(oldDuration)
		_ = Registry.Register(oldRequestSize)
		_ = Registry.Register(oldResponseSize)
		return err
	}
	if err := Registry.Register(responseSizeHistogram); err != nil {
		Registry.Unregister(durationHistogram)
		Registry.Unregister(requestSizeHistogram)
		_ = Registry.Register(oldDuration)
		_ = Registry.Register(oldRequestSize)
		_ = Registry.Register(oldResponseSize)
		return err
	}
	HTTPRequestDuration = durationHistogram
	HTTPRequestSize = requestSizeHistogram
	HTTPResponseSize = responseSizeHistogram
	return nil
}

func validateBuckets(values []float64) error {
	if len(values) == 0 {
		return errors.New("metrics histogram buckets cannot be empty")
	}
	previous := 0.0
	for _, value := range values {
		if value <= previous || math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("metrics histogram buckets must be finite, positive, and strictly increasing")
		}
		previous = value
	}
	return nil
}

func Init(version, commit, buildDate string, records int) {
	AppInfo.WithLabelValues(version, commit, buildDate, runtime.Version()).Set(1)
	AppStartTimestamp.Set(float64(startTime.Unix()))
	ZipRecords.Set(float64(records))
}

func RefreshRuntime() {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	AppUptime.Set(time.Since(startTime).Seconds())
	GoGoroutines.Set(float64(runtime.NumGoroutine()))
	GoMemAlloc.Set(float64(memory.Alloc))
	GoMemSys.Set(float64(memory.Sys))
	gcMu.Lock()
	if memory.NumGC >= lastGC {
		GoGCRuns.Add(float64(memory.NumGC - lastGC))
	}
	if memory.PauseTotalNs >= lastPause {
		GoGCPause.Add(float64(memory.PauseTotalNs-lastPause) / float64(time.Second))
	}
	lastGC, lastPause = memory.NumGC, memory.PauseTotalNs
	gcMu.Unlock()
}

func ObserveHTTP(method, path string, status, requestBytes, responseBytes int, elapsed time.Duration) {
	method = NormalizeHTTPMethod(method)
	path = NormalizePath(path)
	httpTotal.Add(1)
	nowMinute := time.Now().Unix() / 60
	historyMu.Lock()
	bucket := &history[nowMinute%int64(len(history))]
	if bucket.minute != nowMinute {
		bucket.minute = nowMinute
		bucket.count = 0
	}
	bucket.count++
	historyMu.Unlock()
	HTTPRequests.WithLabelValues(method, path, httpStatus(status)).Inc()
	histogramMu.RLock()
	HTTPRequestDuration.WithLabelValues(method, path).Observe(elapsed.Seconds())
	HTTPRequestSize.WithLabelValues(method, path).Observe(float64(requestBytes))
	HTTPResponseSize.WithLabelValues(method, path).Observe(float64(responseBytes))
	histogramMu.RUnlock()
}

func NormalizeHTTPMethod(method string) string {
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS", "HEAD":
		return method
	default:
		return "OTHER"
	}
}

func BeginHTTP() {
	httpActive.Add(1)
	HTTPActiveRequests.Inc()
}

func EndHTTP() {
	httpActive.Add(-1)
	HTTPActiveRequests.Dec()
}

func HTTPStatsSnapshot() (total, requests24h, active uint64) {
	nowMinute := time.Now().Unix() / 60
	cutoff := nowMinute - int64(len(history)) + 1
	historyMu.Lock()
	for _, bucket := range history {
		if bucket.minute >= cutoff && bucket.minute <= nowMinute {
			requests24h += bucket.count
		}
	}
	historyMu.Unlock()
	return httpTotal.Load(), requests24h, uint64(max(httpActive.Load(), 0))
}

func RecordSchedulerTaskStart(name string) {
	SchedulerTasksRunning.WithLabelValues(name).Inc()
}

func RecordSchedulerTaskEnd(name string, elapsed time.Duration, taskErr error) {
	SchedulerTasksRunning.WithLabelValues(name).Dec()
	SchedulerTaskDuration.WithLabelValues(name).Observe(elapsed.Seconds())
	SchedulerLastRun.WithLabelValues(name).Set(float64(time.Now().Unix()))
	status := "success"
	if taskErr != nil {
		status = "error"
	}
	SchedulerTasks.WithLabelValues(name, status).Inc()
}

func NormalizePath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if isNumericID(part) || isUUID(part) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func isNumericID(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, char := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if char != '-' {
				return false
			}
			continue
		}
		digit := '0' <= char && char <= '9'
		lowerHex := 'a' <= char && char <= 'f'
		upperHex := 'A' <= char && char <= 'F'
		if !digit && !lowerHex && !upperHex {
			return false
		}
	}
	return true
}

func StartRuntimeCollector(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				RefreshRuntime()
			}
		}
	}()
}

func httpStatus(status int) string {
	if status < 100 || status > 599 {
		return "500"
	}
	return strconv.Itoa(status)
}
