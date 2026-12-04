package tui

import (
	"bytes"
	"testing"
)

func TestCursorStyleWriterTracksAlternateScreen(t *testing.T) {
	var output bytes.Buffer
	writer := &cursorStyleWriter{output: &output}

	if n, err := writer.Write([]byte(altScreenEnter)); err != nil || n != len(altScreenEnter) {
		t.Fatalf("write alternate-screen entry = %d, %v", n, err)
	}
	if n, err := writer.Write([]byte("view")); err != nil || n != len("view") {
		t.Fatalf("write view = %d, %v", n, err)
	}
	if n, err := writer.Write([]byte(altScreenExit)); err != nil || n != len(altScreenExit) {
		t.Fatalf("write alternate-screen exit = %d, %v", n, err)
	}

	want := altScreenEnter + cursorBlinkBar + "view" + altScreenExit + cursorDefault
	if got := output.String(); got != want {
		t.Fatalf("terminal output = %q, want %q", got, want)
	}
}
