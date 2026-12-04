package app

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestCLICommandErrorsUseSelectedLanguage(t *testing.T) {
	previous := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	printCLICommandError("es", "service_command_failed", errors.New("permission denied"))
	os.Stderr = previous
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
	message := string(output)
	if !strings.Contains(message, "Falló el comando del servicio") || !strings.Contains(message, "permission denied") {
		t.Fatalf("localized command error = %q", message)
	}
}

func TestUnknownMaintenanceVerbUsesUsageExitCodeAndSelectedLanguage(t *testing.T) {
	previousArgs, previousFlags, previousStderr := os.Args, flag.CommandLine, os.Stderr
	t.Cleanup(func() { os.Args, flag.CommandLine, os.Stderr = previousArgs, previousFlags, previousStderr })
	os.Args = []string{"zipcodes", "--maintenance", "mystery", "--lang", "es"}
	flag.CommandLine = flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	configuration, err := config.Load([]string{"--maintenance", "mystery", "--lang", "es"})
	if err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	code := RunCommand(context.Background(), configuration)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = previousStderr
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if code != 2 {
		t.Fatalf("unknown maintenance verb exit code = %d, want 2; output: %s", code, output)
	}
	if !strings.Contains(string(output), "Error: Comando de mantenimiento desconocido: mystery.") || !strings.Contains(string(output), "Ejecute zipcodes --help para ver el uso.") {
		t.Fatalf("Spanish unknown maintenance output = %q", output)
	}
}
