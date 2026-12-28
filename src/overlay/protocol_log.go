package overlay

import (
	"bytes"
	"sync"

	"github.com/apimgr/zipcodes/src/logging"
)

type protocolLogWriter struct {
	mu   sync.Mutex
	kind string
	line []byte
}

func newProtocolLogWriter(kind string) *protocolLogWriter {
	return &protocolLogWriter{kind: kind}
}

func (w *protocolLogWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	originalLength := len(data)
	for len(data) > 0 {
		if index := bytes.IndexByte(data, '\n'); index >= 0 {
			w.line = append(w.line, data[:index]...)
			logging.Record(w.kind, w.line)
			w.line = w.line[:0]
			data = data[index+1:]
			continue
		}
		w.line = append(w.line, data...)
		data = nil
		if len(w.line) >= 64*1024 {
			logging.Record(w.kind, w.line)
			w.line = w.line[:0]
		}
	}
	return originalLength, nil
}

func (w *protocolLogWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.line) > 0 {
		logging.Record(w.kind, w.line)
		w.line = nil
	}
}
