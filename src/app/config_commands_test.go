package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestMaintenanceConfigShowDispatchesReadOnlyOutput(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "server.yml"), []byte("server:\n  port: '8080'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets.yml"), []byte("server:\n  token: private-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configuration, err := config.Load([]string{"--config", root, "--maintenance", "config", "show"})
	if err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(root, "maintenance-config-show.txt")
	writer, err := os.Create(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	t.Cleanup(func() { os.Stdout = previousStdout })
	os.Stdout = writer
	code := runCommand(context.Background(), configuration)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(string(output), `server.port = "8080" (source: server.yml)`) || strings.Contains(string(output), "private-token") {
		t.Fatalf("config show dispatch code=%d output=%q", code, output)
	}
}

func TestWriteConfigShowAppliesEnvironmentAndFlagOverrides(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  port: '8080'\n  address: '::'\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(root, "database")
	t.Setenv("PORT", "9090")
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("DATABASE_DIR", databaseDir)
	t.Setenv("DOMAIN", "zip.example.test")
	t.Setenv("TZ", "Pacific/Honolulu")
	t.Setenv("DEBUG", "true")
	t.Setenv("PID_FILE", "/private/pid")
	options := config.RuntimeOptions{
		ConfigDir: root, ConfigPath: serverPath, DataDir: dataDir, LogsDir: filepath.Join(root, "logs"),
		CacheDir: filepath.Join(root, "cache"), BackupDir: filepath.Join(root, "backups"),
		Address: "127.0.0.1", RawArguments: []string{"--address", "127.0.0.1", "--lang=fr"},
		Lang: "fr",
	}
	var output bytes.Buffer
	if err := writeConfigShow(&output, serverPath, options); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`server.port = "9090" (source: PORT)`,
		`server.address = "127.0.0.1" (source: --address)`,
		`lang = "fr" (source: --lang)`,
		`data.dir = "` + dataDir + `" (source: DATA_DIR)`,
		`environment.DATABASE_DIR = "` + databaseDir + `" (source: environment)`,
		`environment.DOMAIN = "zip.example.test" (source: environment)`,
		`environment.TZ = "Pacific/Honolulu" (source: environment)`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("config show output does not contain %q", want)
		}
	}
	for _, forbidden := range []string{"DEBUG", "PID_FILE", "/private/pid"} {
		if strings.Contains(output.String(), forbidden) {
			t.Errorf("config show output contains excluded value %q", forbidden)
		}
	}
}
