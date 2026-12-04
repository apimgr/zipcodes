package app

import (
	"io"
	"os"
	"testing"
)

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	defer func() { os.Stdout = previous }()
	run()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func captureStdoutAndStderr(t *testing.T, run func()) (string, string) {
	t.Helper()
	previousOut, previousErr := os.Stdout, os.Stderr
	outReader, outWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errReader, errWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outWriter, errWriter
	run()
	os.Stdout, os.Stderr = previousOut, previousErr
	if err := outWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errWriter.Close(); err != nil {
		t.Fatal(err)
	}
	stdout, err := io.ReadAll(outReader)
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(errReader)
	if err != nil {
		t.Fatal(err)
	}
	if err := outReader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errReader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(stdout), string(stderr)
}
