package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestParseDataExportArguments(t *testing.T) {
	owner, output, err := parseDataExportArguments([]string{"--output", "export.json", "--owner", "own_12345678"}, "en")
	if err != nil || owner != "own_12345678" || output != "export.json" {
		t.Fatalf("parsed export args = %q, %q, %v", owner, output, err)
	}
	for _, arguments := range [][]string{
		{}, {"--owner"}, {"--owner", ""}, {"--owner", "a", "--owner", "b"},
		{"--owner", "a", "--output", "x", "--output", "y"}, {"--owner", "a", "--unknown"},
	} {
		if _, _, err := parseDataExportArguments(arguments, "es"); err == nil || err.Error() != "Uso: --maintenance data export --owner PREFIX [--output FILE]" {
			t.Errorf("parseDataExportArguments(%q) error = %v", arguments, err)
		}
	}
}

func TestParseDataDeleteArguments(t *testing.T) {
	for _, test := range []struct {
		arguments []string
		owner     string
		skip      bool
		wantErr   bool
	}{
		{arguments: []string{"--owner", "own_123"}, owner: "own_123"},
		{arguments: []string{"--yes", "--owner=own_123"}, owner: "own_123", skip: true},
		{arguments: []string{}, wantErr: true},
		{arguments: []string{"--owner", ""}, wantErr: true},
		{arguments: []string{"--owner", "x", "--owner", "y"}, wantErr: true},
		{arguments: []string{"--owner", "x", "--unknown"}, wantErr: true},
	} {
		owner, skip, err := parseDataDeleteArguments(test.arguments, "en")
		if (err != nil) != test.wantErr || owner != test.owner || skip != test.skip {
			t.Errorf("parseDataDeleteArguments(%q) = %q, %t, %v", test.arguments, owner, skip, err)
		}
	}
}

func TestWriteOwnerDataExportUsesPrivateExclusiveFile(t *testing.T) {
	directory := t.TempDir()
	name := filepath.Join(directory, "owner-export.json")
	contents := []byte("{\"format\":1}\n")
	if err := writeOwnerDataExport(name, "owner-id", time.Now(), contents, &bytes.Buffer{}); err != nil {
		t.Fatalf("writeOwnerDataExport() error = %v", err)
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("export permissions = %04o, want 0600", info.Mode().Perm())
	}
	if err := writeOwnerDataExport(name, "owner-id", time.Now(), []byte("replacement"), &bytes.Buffer{}); !os.IsExist(err) {
		t.Fatalf("existing export overwrite error = %v", err)
	}
	actual, err := os.ReadFile(name)
	if err != nil || !bytes.Equal(actual, contents) {
		t.Fatalf("existing export contents = %q, error = %v", actual, err)
	}
}

func TestWriteOwnerDataExportStdout(t *testing.T) {
	var stdout bytes.Buffer
	want := []byte("{\"format\":1}\n")
	if err := writeOwnerDataExport("-", "owner-id", time.Now(), want, &stdout); err != nil {
		t.Fatalf("writeOwnerDataExport() stdout error = %v", err)
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Fatalf("stdout = %q, want %q", stdout.Bytes(), want)
	}
}

func TestWriteOwnerDataExportBuildsSafeDefaultName(t *testing.T) {
	oldDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if err := os.Chdir(directory); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(oldDirectory); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := writeOwnerDataExport("", "../owner", now, []byte("unsafe"), &bytes.Buffer{}); err == nil {
		t.Fatal("unsafe owner identifier was accepted in the default filename")
	}
	name := "zipcodes-export-0123456789abcdef0123456789abcdef-20261130.json"
	if err := writeOwnerDataExport("", "0123456789abcdef0123456789abcdef", now, []byte("safe"), &bytes.Buffer{}); err != nil {
		t.Fatalf("writeOwnerDataExport() with a valid owner ID: %v", err)
	}
	if contents, err := os.ReadFile(filepath.Join(directory, name)); err != nil || string(contents) != "safe" {
		t.Fatalf("default export file = %q, error = %v", contents, err)
	}
}

func TestHandleDataMaintenanceExportsOwnerAndAuditsLifecycle(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	logsDir := filepath.Join(root, "logs")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dataDir, "db", "sqlite", "server.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("owner-export-cli", database.APIToken{
		Kind: "primary", TokenHash: "private-hash-value", TokenPrefix: "own_export_cli", TokenLast4: "1111", TokenEnc: "private-encrypted-value",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	serverConfig := fmt.Sprintf("server:\n  database:\n    driver: sqlite\n    url: %q\n  logs:\n    audit:\n      enabled: true\n      events: {}\n", databasePath)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(serverConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(root, "owner.json")
	if err := HandleDataMaintenance([]string{"export", "--owner", "own_export_cli", "--output", outputPath}, configDir, dataDir, logsDir, "en"); err != nil {
		t.Fatalf("HandleDataMaintenance() error = %v", err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"owner-export-cli"`) || !strings.Contains(string(data), `"own_export_cli"`) || strings.Contains(string(data), "private-hash-value") || strings.Contains(string(data), "private-encrypted-value") {
		t.Fatalf("export contents disclose missing or secret fields: %s", data)
	}
	info, err := os.Stat(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("export mode = %v, want 0600", info.Mode().Perm())
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"compliance.data_export_requested", "compliance.data_export_completed"} {
		if !strings.Contains(string(audit), event) {
			t.Errorf("audit log does not contain %q: %s", event, audit)
		}
	}
}

func TestDeleteOwnerDataCommitsDeletionAndCompletionAudit(t *testing.T) {
	root := t.TempDir()
	databasePath := filepath.Join(root, "data", "server.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-delete-cli", database.APIToken{
		Kind: "primary", TokenHash: "delete-primary", TokenPrefix: "own_delete_primary", TokenLast4: "1122", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-delete-cli", database.APIToken{
		Kind: "linked", TokenHash: "delete-linked", TokenPrefix: "own_delete_linked", TokenLast4: "3344", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Logs.Audit.Enabled = true
	logsDir := filepath.Join(root, "logs")
	manager, err := configureDataAuditLogger(cfg, logsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteOwnerData(db, "own_delete_primary", true, "en"); err != nil {
		t.Fatalf("deleteOwnerData() error = %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OwnerDeletionTargetByPrefix(t.Context(), "own_delete_"); !errors.Is(err, database.ErrOwnerTokenNotFound) {
		t.Fatalf("owner token remains after deletion: %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "compliance.data_deletion_requested") || !strings.Contains(string(contents), "compliance.data_deletion_completed") || strings.Contains(string(contents), "delete-primary") {
		t.Fatalf("deletion audit lifecycle is incomplete or exposes a credential: %s", contents)
	}
}
