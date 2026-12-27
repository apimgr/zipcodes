package database

import (
	"strings"
	"testing"
)

func TestRewritePostgresSQLAdaptsApplicationWorkload(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, body BLOB NOT NULL, created_at DATETIME, timestamp INTEGER NOT NULL DEFAULT (strftime('%s', 'now')))`
	got := rewriteDatabaseSQL(query, true, true)
	for _, expected := range []string{"srv_audit_log", "BIGSERIAL PRIMARY KEY", "body BYTEA NOT NULL", "created_at TIMESTAMP", "timestamp BIGINT NOT NULL", "EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)"} {
		if !strings.Contains(got, expected) {
			t.Errorf("rewritten PostgreSQL schema %q does not contain %q", got, expected)
		}
	}
}

func TestRewritePostgresSQLNumbersOnlyParameterPlaceholders(t *testing.T) {
	query := `SELECT zip_code FROM zipcodes WHERE zip_code = ? AND city = 'what?' AND state = "state?" -- comment ?`
	got := rewriteDatabaseSQL(query, true, true)
	want := `SELECT zip_code FROM srv_zipcodes WHERE zip_code = $1 AND city = 'what?' AND state = "state?" -- comment ?`
	if got != want {
		t.Fatalf("rewritten query = %q, want %q", got, want)
	}
}

func TestRewritePostgresSQLConvertsSQLiteMetadataAndFunctions(t *testing.T) {
	query := rewriteDatabaseSQL(`PRAGMA table_info(api_tokens)`, true, true)
	for _, expected := range []string{"information_schema.columns", "srv_api_tokens", "PRIMARY KEY"} {
		if !strings.Contains(query, expected) {
			t.Errorf("metadata query %q does not contain %q", query, expected)
		}
	}
	query = rewritePostgresSQL(`SELECT printf('%05d', zip_code) FROM zipcodes WHERE zip_code=?`)
	if !strings.Contains(query, "LPAD(CAST(zip_code AS TEXT), 5, '0')") || !strings.Contains(query, "zip_code=$1") {
		t.Fatalf("ZIP formatting query was not adapted: %q", query)
	}
	query = rewritePostgresSQL(`UPDATE ip_blocks SET expires_at=MAX(expires_at, ?) WHERE ip=?`)
	if !strings.Contains(query, "GREATEST(expires_at, $1)") || !strings.Contains(query, "ip=$2") {
		t.Fatalf("scalar MAX query was not adapted: %q", query)
	}
}

func TestRewritePostgresSQLConvertsInsertIgnore(t *testing.T) {
	got := rewriteDatabaseSQL(`INSERT OR IGNORE INTO security_thanks(tracking_id) VALUES(?)`, true, true)
	if got != `INSERT INTO srv_security_thanks(tracking_id) VALUES($1) ON CONFLICT DO NOTHING` {
		t.Fatalf("rewritten INSERT OR IGNORE = %q", got)
	}
}

func TestPostgresMirrorCacheMapsDatabaseTypes(t *testing.T) {
	for input, expected := range map[string]string{"integer": "INTEGER", "boolean": "INTEGER", "bytea": "BLOB", "text": "TEXT", "double precision": "REAL"} {
		if got := postgresCacheSQLiteType(input); got != expected {
			t.Errorf("postgresCacheSQLiteType(%q) = %q, want %q", input, got, expected)
		}
	}
}
