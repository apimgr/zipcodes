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

	"github.com/apimgr/zipcodes/src/database"
)

type tokenSummaryWriter struct{ err error }

func (writer tokenSummaryWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

func TestTokenMaintenanceRejectsUnsupportedOperations(t *testing.T) {
	err := HandleTokenMaintenance([]string{"drop", "prefix"}, t.TempDir(), t.TempDir(), "es")
	if err == nil || !strings.Contains(err.Error(), "Uso: --maintenance token list | revoke PREFIX [--yes]") {
		t.Fatalf("unsupported token operation error = %v", err)
	}
}

func TestTokenRevocationUsesDocumentedLogDirectoryOverride(t *testing.T) {
	if !isElevatedAtStart() {
		t.Skip("token revocation maintenance test requires an elevated test process")
	}
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	logsDir := filepath.Join(root, "logs")
	legacyLogsDir := filepath.Join(root, "legacy-logs")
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
	if err := db.CreateOwnerWithPrimaryToken("token-command-owner", database.APIToken{
		Kind: "primary", TokenHash: strings.Repeat("a", 64), TokenPrefix: "own_log_override",
		TokenLast4: "1234", TokenEnc: "encrypted",
	}); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close test database after setup failure: %v", closeErr)
		}
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	configContents := fmt.Sprintf("server:\n  database:\n    driver: sqlite\n    url: %q\n  logs:\n    audit:\n      enabled: true\n      events: {}\n", databasePath)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(configContents), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOG_DIR", logsDir)
	t.Setenv("LOGS_DIR", legacyLogsDir)
	if err := HandleTokenMaintenance([]string{"revoke", "own_log_override", "--yes"}, configDir, dataDir, "en"); err != nil {
		t.Fatalf("HandleTokenMaintenance(revoke) error = %v", err)
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "token.revoked") {
		t.Fatalf("documented LOG_DIR audit log lacks token.revoked event: %s", audit)
	}
	if _, err := os.Stat(filepath.Join(legacyLogsDir, "audit.log")); !os.IsNotExist(err) {
		t.Fatalf("token command wrote audit log under undocumented LOGS_DIR: err=%v", err)
	}
}

func TestParseTokenMaintenanceArguments(t *testing.T) {
	for _, test := range []struct {
		arguments []string
		operation string
		prefix    string
		skip      bool
		wantErr   bool
	}{
		{arguments: []string{"list"}, operation: "list"},
		{arguments: []string{"revoke", "own_abcd"}, operation: "revoke", prefix: "own_abcd"},
		{arguments: []string{"revoke", "own_abcd", "--yes"}, operation: "revoke", prefix: "own_abcd", skip: true},
		{arguments: []string{"revoke", ""}, wantErr: true},
		{arguments: []string{"revoke", "x", "--yes", "--yes"}, wantErr: true},
		{arguments: []string{"delete", "x"}, wantErr: true},
	} {
		operation, prefix, skip, err := parseTokenMaintenanceArguments(test.arguments, "en")
		if (err != nil) != test.wantErr || operation != test.operation || prefix != test.prefix || skip != test.skip {
			t.Errorf("parseTokenMaintenanceArguments(%q) = %q, %q, %t, %v", test.arguments, operation, prefix, skip, err)
		}
	}
}

func TestLocalizedTokenKinds(t *testing.T) {
	if got := localizedTokenKind("es", "primary"); got != "Principal" {
		t.Fatalf("Spanish primary kind = %q", got)
	}
	if got := localizedTokenKind("fr", "linked"); got != "Associé" {
		t.Fatalf("French linked kind = %q", got)
	}
	if got := localizedTokenKind("en", "unknown"); got != "unknown" {
		t.Fatalf("unknown token kind = %q", got)
	}
}

func TestWriteTokenSummariesLocalizesMetadataWithoutTokenValues(t *testing.T) {
	t.Setenv("TZ", "UTC")
	created := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	lastUsed := created.Add(time.Hour)
	summaries := []database.APITokenSummary{{
		Prefix:     "zc_abc123",
		Kind:       "linked",
		OwnerID:    "owner-1",
		Name:       "automation",
		CreatedAt:  created,
		LastUsedAt: &lastUsed,
		Status:     "active",
	}}
	var output bytes.Buffer
	if err := writeTokenSummaries(&output, summaries, "es"); err != nil {
		t.Fatalf("writeTokenSummaries() error = %v", err)
	}
	want := "Prefijo\tTipo\tPropietario\tNombre\tCreado\tÚltimo uso\tEstado\n" +
		"zc_abc123\tVinculado\towner-1\tautomation\t30/11/2026 12:00:00 UTC\t30/11/2026 13:00:00 UTC\tActivo\n"
	if output.String() != want {
		t.Fatalf("token summary output = %q, want %q", output.String(), want)
	}

	output.Reset()
	summaries[0].LastUsedAt = nil
	if err := writeTokenSummaries(&output, summaries, "en"); err != nil {
		t.Fatalf("writeTokenSummaries() without last-used time error = %v", err)
	}
	if !strings.Contains(output.String(), "zc_abc123\tLinked\towner-1\tautomation\tNovember 30, 2026 at 12:00:00 UTC\t\tActive") {
		t.Fatalf("missing last-used value is not blank: %q", output.String())
	}
}

func TestWriteTokenSummariesReturnsOutputErrors(t *testing.T) {
	want := errors.New("output unavailable")
	if err := writeTokenSummaries(tokenSummaryWriter{err: want}, nil, "en"); !errors.Is(err, want) {
		t.Fatalf("writeTokenSummaries() error = %v, want %v", err, want)
	}
}
