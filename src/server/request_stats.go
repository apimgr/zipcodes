package server

import (
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/database"
)

const requestStatsFlushInterval = time.Minute

type requestStats struct {
	mu           sync.Mutex
	db           *database.DB
	total        uint64
	pendingTotal uint64
	hourly       map[int64]uint64
	pendingHours map[int64]uint64
	active       int64
	lastFlush    time.Time
	stop         chan struct{}
	done         chan struct{}
}

func newRequestStats(db *database.DB) *requestStats {
	now := time.Now()
	stats := &requestStats{db: db, hourly: make(map[int64]uint64), pendingHours: make(map[int64]uint64), lastFlush: now}
	if err := db.InitializeHealthStats(); err != nil {
		log.Printf("Warning: request health statistics could not be initialized: %v", err)
		return stats
	}
	total, hours, err := db.GetHealthRequestStats(now)
	if err != nil {
		log.Printf("Warning: request health statistics could not be loaded: %v", err)
		return stats
	}
	if total > 0 {
		stats.total = uint64(total)
	}
	stats.hourly = hours
	return stats
}

func (stats *requestStats) begin() {
	stats.mu.Lock()
	stats.active++
	stats.mu.Unlock()
}

func (stats *requestStats) finish(path string) {
	stats.mu.Lock()
	if stats.active > 0 {
		stats.active--
	}
	if !excludedHealthStatPath(path) {
		now := time.Now()
		hour := now.Unix() / 3600
		stats.total++
		stats.pendingTotal++
		stats.hourly[hour]++
		stats.pendingHours[hour]++
	}
	if time.Since(stats.lastFlush) >= requestStatsFlushInterval {
		stats.flushLocked(time.Now())
	}
	stats.pruneHours(time.Now())
	stats.mu.Unlock()
}

func (stats *requestStats) snapshot(now time.Time) (total, last24h uint64, active int) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	stats.pruneHours(now)
	for _, count := range stats.hourly {
		last24h += count
	}
	return stats.total, last24h, int(stats.active)
}

func (stats *requestStats) activeCount() int {
	if stats == nil {
		return 0
	}
	stats.mu.Lock()
	defer stats.mu.Unlock()
	return int(stats.active)
}

func (stats *requestStats) pruneHours(now time.Time) {
	cutoff := now.Unix()/3600 - 23
	for hour := range stats.hourly {
		if hour < cutoff {
			delete(stats.hourly, hour)
		}
	}
}

func (stats *requestStats) flushLocked(now time.Time) {
	if stats.pendingTotal == 0 {
		stats.lastFlush = now
		return
	}
	currentHour := now.Unix() / 3600
	if err := stats.db.FlushHealthRequestCounts(stats.pendingTotal, stats.pendingHours, currentHour); err != nil {
		log.Printf("Warning: request health statistics could not be persisted: %v", err)
		stats.lastFlush = now
		return
	}
	stats.pendingTotal = 0
	stats.pendingHours = make(map[int64]uint64)
	stats.lastFlush = now
}

func (stats *requestStats) startPersistence() {
	stats.mu.Lock()
	if stats.stop != nil {
		stats.mu.Unlock()
		return
	}
	stats.stop = make(chan struct{})
	stats.done = make(chan struct{})
	stop, done := stats.stop, stats.done
	stats.mu.Unlock()
	go func() {
		ticker := time.NewTicker(requestStatsFlushInterval)
		defer ticker.Stop()
		defer close(done)
		for {
			select {
			case now := <-ticker.C:
				stats.mu.Lock()
				stats.flushLocked(now)
				stats.pruneHours(now)
				stats.mu.Unlock()
			case <-stop:
				stats.mu.Lock()
				stats.flushLocked(time.Now())
				stats.mu.Unlock()
				return
			}
		}
	}()
}

func (stats *requestStats) stopPersistence() {
	stats.mu.Lock()
	stop, done := stats.stop, stats.done
	if stop != nil {
		close(stop)
		stats.stop = nil
	}
	stats.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *Server) healthStatsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.healthStats == nil {
			next.ServeHTTP(w, r)
			return
		}
		s.healthStats.begin()
		defer s.healthStats.finish(r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

// FlushHealthStats persists pending request counts during graceful shutdown.
func (s *Server) FlushHealthStats() {
	if s.healthStats == nil {
		return
	}
	s.healthStats.mu.Lock()
	s.healthStats.flushLocked(time.Now())
	s.healthStats.mu.Unlock()
}

// StartHealthStatsPersistence starts the one-minute persistence batch loop.
func (s *Server) StartHealthStatsPersistence() {
	if s.healthStats != nil {
		s.healthStats.startPersistence()
	}
}

// StopHealthStatsPersistence flushes pending stats and stops the batch loop.
func (s *Server) StopHealthStatsPersistence() {
	if s.healthStats != nil {
		s.healthStats.stopPersistence()
	}
}

func excludedHealthStatPath(path string) bool {
	if path == "/healthz" || strings.HasSuffix(path, "/server/healthz") || strings.HasSuffix(path, "/server/healthz.txt") || path == "/api/healthz" {
		return true
	}
	if path == "/metrics" || strings.HasPrefix(path, "/metrics/") || path == "/server/metrics" || strings.HasPrefix(path, "/server/metrics/") || path == "/api/metrics" || strings.HasPrefix(path, "/api/metrics/") {
		return true
	}
	return strings.Contains(path, "/server/metrics/") || strings.HasSuffix(path, "/server/metrics")
}
