package tui

import (
	"io"
	"strings"
	"sync"
)

const (
	altScreenEnter = "\x1b[?1049h"
	altScreenExit  = "\x1b[?1049l"
	cursorBlinkBar = "\x1b[5 q"
	cursorDefault  = "\x1b[0 q"
)

type cursorStyleWriter struct {
	mu     sync.Mutex
	output io.Writer
}

func (writer *cursorStyleWriter) Write(data []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()

	n, err := writer.output.Write(data)
	if err != nil {
		return n, err
	}
	if n != len(data) {
		return n, io.ErrShortWrite
	}

	sequence := string(data)
	if strings.Contains(sequence, altScreenEnter) {
		if _, err := io.WriteString(writer.output, cursorBlinkBar); err != nil {
			return n, err
		}
	}
	if strings.Contains(sequence, altScreenExit) {
		if _, err := io.WriteString(writer.output, cursorDefault); err != nil {
			return n, err
		}
	}
	return n, nil
}
