package metrics

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type LogEntry struct {
	Timestamp time.Time
	Level     string
	Source    string
	Line      string
}

var logBuffer = struct {
	sync.Mutex
	entries []LogEntry
}{entries: make([]LogEntry, 0, 1000)}

func RecordHTTPLog(method, path string, status int, elapsed time.Duration, maximum int) {
	if maximum <= 0 {
		maximum = 1000
	}
	path = strings.SplitN(path, "?", 2)[0]
	entry := LogEntry{Timestamp: time.Now().UTC(), Level: "info", Source: "http", Line: fmt.Sprintf("method=%q path=%q status=%d duration_seconds=%.6f", method, path, status, elapsed.Seconds())}
	logBuffer.Lock()
	defer logBuffer.Unlock()
	logBuffer.entries = append(logBuffer.entries, entry)
	if len(logBuffer.entries) > maximum {
		logBuffer.entries = append([]LogEntry(nil), logBuffer.entries[len(logBuffer.entries)-maximum:]...)
	}
}

func LokiEntries(maximum int, maxAge time.Duration) []LogEntry {
	if maximum <= 0 {
		maximum = 1000
	}
	cutoff := time.Now().Add(-maxAge)
	logBuffer.Lock()
	defer logBuffer.Unlock()
	entries := make([]LogEntry, 0, maximum)
	for i := len(logBuffer.entries) - 1; i >= 0 && len(entries) < maximum; i-- {
		entry := logBuffer.entries[i]
		if maxAge > 0 && entry.Timestamp.Before(cutoff) {
			continue
		}
		entries = append(entries, entry)
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return entries
}
