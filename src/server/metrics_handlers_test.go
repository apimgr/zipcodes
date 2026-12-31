package server

import (
	"errors"
	"net/http"
	"testing"
)

var errMetricsResponseWrite = errors.New("metrics response write failed")

type metricsFailureWriter struct {
	header http.Header
}

func (w *metricsFailureWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (*metricsFailureWriter) WriteHeader(int) {}

func (*metricsFailureWriter) Write([]byte) (int, error) {
	return 0, errMetricsResponseWrite
}

func TestEncodeMetricsJSONReturnsResponseWriteError(t *testing.T) {
	err := encodeMetricsJSON(&metricsFailureWriter{}, map[string]bool{"enabled": true})
	if !errors.Is(err, errMetricsResponseWrite) {
		t.Fatalf("encodeMetricsJSON() error = %v, want wrapped response write error", err)
	}
}
