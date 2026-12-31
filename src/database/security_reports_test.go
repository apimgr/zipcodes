package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/templateversion"
)

func TestSecurityReportOperatorQueriesAndDisclosure(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	created := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	if err := db.CreateSecurityReport(ctx, SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "server", Status: "received",
		BodyEncrypted: []byte("ciphertext"), BodyAlgorithm: "aes-256-gcm", ContactEncrypted: []byte("encrypted-contact"),
		ResearcherLanguage: "fr", CreditPreference: "anon", TokenHash: strings.Repeat("a", 64), CreatedAt: created,
	}); err != nil {
		t.Fatal(err)
	}
	reports, err := db.ListSecurityReports(ctx, "received")
	if err != nil || len(reports) != 1 {
		t.Fatalf("list reports = %#v, err=%v", reports, err)
	}
	if len(reports[0].BodyEncrypted) != 0 || reports[0].TrackingID != "sec_0123456789abcdef" {
		t.Fatalf("list exposed body or wrong identity: %#v", reports[0])
	}
	report, err := db.GetSecurityReport(ctx, reports[0].TrackingID)
	if err != nil || string(report.BodyEncrypted) != "ciphertext" || report.BodyAlgorithm != "aes-256-gcm" || report.ResearcherLanguage != "fr" {
		t.Fatalf("get report = %#v, err=%v", report, err)
	}
	status, comment, disclosureDate, severity := "disclosed", "Patch released", "2026-12-01", "critical"
	updated := created.Add(time.Hour)
	if err := db.UpdateSecurityReport(ctx, report.TrackingID, &status, &comment, &disclosureDate, &severity, updated); err != nil {
		t.Fatal(err)
	}
	report, err = db.GetSecurityReport(ctx, report.TrackingID)
	if err != nil || report.Status != status || report.ResearcherComment != comment || !report.DisclosureDate.Valid || report.DisclosureDate.String != disclosureDate || report.Severity != severity || !report.ClosedAt.Valid {
		t.Fatalf("updated report = %#v, err=%v", report, err)
	}
	thanks, err := db.ListSecurityThanks(ctx)
	if err != nil || len(thanks) != 1 || thanks[0].Credit != "Anonymous Researcher #1" || thanks[0].Severity != "critical" {
		t.Fatalf("disclosure thanks = %#v, err=%v", thanks, err)
	}
	if err := db.UpdateSecurityReport(ctx, report.TrackingID, &status, nil, nil, nil, updated.Add(time.Minute)); err != nil {
		t.Fatalf("idempotent disclosure update: %v", err)
	}
	thanks, err = db.ListSecurityThanks(ctx)
	if err != nil || len(thanks) != 1 {
		t.Fatalf("repeated disclosure duplicated thanks: %#v, err=%v", thanks, err)
	}
	backward := "triaged"
	if err := db.UpdateSecurityReport(ctx, report.TrackingID, &backward, nil, nil, nil, updated.Add(2*time.Hour)); err == nil {
		t.Fatal("backward status transition succeeded")
	}
	deleted, err := db.CleanupSecurityReports(ctx, updated.Add(31*24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("cleanup deleted %d reports, err=%v", deleted, err)
	}
	if _, err := db.GetSecurityReport(ctx, report.TrackingID); err == nil {
		t.Fatal("closed report remained after its retention window")
	}
	thanks, err = db.ListSecurityThanks(ctx)
	if err != nil || len(thanks) != 1 {
		t.Fatalf("report cleanup removed public thanks: %#v, err=%v", thanks, err)
	}
}

func TestSecurityReportLanguageMigrationDefaultsLegacyRowsToEnglish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "security-reports-legacy.db")
	legacy, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE dataset_metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO dataset_metadata(key,value) VALUES('server.template_version',?)`, templateversion.Current); err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE security_reports (
		tracking_id TEXT PRIMARY KEY, id_window INTEGER NOT NULL, severity TEXT NOT NULL,
		component TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'received', body_enc BLOB NOT NULL,
		body_alg TEXT NOT NULL, contact_enc BLOB, credit_pref TEXT NOT NULL DEFAULT 'no',
		credit_name TEXT, researcher_comment TEXT NOT NULL DEFAULT '', disclosure_date TEXT,
		cve_requested INTEGER NOT NULL DEFAULT 0, token_hash TEXT NOT NULL, token_last_used TEXT,
		created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		closed_at TEXT)`)
	if err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	_, err = legacy.Exec(`INSERT INTO security_reports(tracking_id,id_window,severity,component,body_enc,body_alg,token_hash,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		"sec_0123456789abcdef", 1, "high", "server", []byte("ciphertext"), "aes-256-gcm", strings.Repeat("a", 64), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	if err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	report, err := db.GetSecurityReport(context.Background(), "sec_0123456789abcdef")
	if err != nil || report.ResearcherLanguage != "en" {
		t.Fatalf("migrated legacy report language = %q, err=%v", report.ResearcherLanguage, err)
	}
}

func TestSecurityReportIDWindowBackfillsFromUTCWithinSchemaUpdate(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.conn.ExecContext(ctx, `DROP TABLE security_reports`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE TABLE security_reports (
		tracking_id TEXT PRIMARY KEY, severity TEXT NOT NULL, component TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'received', body_enc BLOB NOT NULL, body_alg TEXT NOT NULL,
		contact_enc BLOB, researcher_language TEXT NOT NULL DEFAULT 'en', credit_pref TEXT NOT NULL DEFAULT 'no',
		credit_name TEXT, researcher_comment TEXT NOT NULL DEFAULT '', disclosure_date TEXT,
		cve_requested INTEGER NOT NULL DEFAULT 0, token_hash TEXT NOT NULL, token_last_used TEXT,
		created_at TEXT NOT NULL, updated_at TEXT NOT NULL, closed_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO security_reports(tracking_id,severity,component,body_enc,body_alg,token_hash,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"sec_0123456789abcdef", "high", "server", []byte("ciphertext"), "aes-256-gcm", strings.Repeat("a", 64), createdAt.Format(time.RFC3339Nano), createdAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := db.createSchema(); err != nil {
		t.Fatalf("add and backfill id_window: %v", err)
	}
	var got int64
	if err := db.conn.QueryRowContext(ctx, `SELECT id_window FROM security_reports WHERE tracking_id=?`, "sec_0123456789abcdef").Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := createdAt.Unix() / 172800
	if got != want {
		t.Fatalf("id_window = %d, want %d", got, want)
	}
}

func TestSecurityReportIDWindowDoesNotGuessUnparseableCreationTime(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.conn.ExecContext(ctx, `DROP TABLE security_reports`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO security_reports(tracking_id,created_at) VALUES('sec_invalid','not-a-time')`); err != nil {
		t.Fatal(err)
	}
	if err := db.createSchema(); err == nil || !strings.Contains(err.Error(), "sec_invalid") {
		t.Fatalf("unparseable report creation time error = %v", err)
	}
	var idWindowColumns int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('security_reports') WHERE name='id_window'`).Scan(&idWindowColumns); err != nil {
		t.Fatal(err)
	}
	if idWindowColumns != 0 {
		t.Fatalf("failed schema update left %d id_window columns", idWindowColumns)
	}
}

func TestSecurityReportLanguageStoresOnlySupportedLocaleCodes(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.CreateSecurityReport(context.Background(), SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "server",
		BodyEncrypted: []byte("ciphertext"), BodyAlgorithm: "aes-256-gcm", TokenHash: strings.Repeat("a", 64),
		ResearcherLanguage: "es-MX",
	}); err != nil {
		t.Fatal(err)
	}
	report, err := db.GetSecurityReport(context.Background(), "sec_0123456789abcdef")
	if err != nil || report.ResearcherLanguage != "es" {
		t.Fatalf("stored regional locale = %q, err=%v", report.ResearcherLanguage, err)
	}
}

func TestCheckSecurityStatusTokenDoesNotConsumeCredential(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	const token = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	tokenBytes, err := hex.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	tokenHash := sha256.Sum256(tokenBytes)
	if err := db.CreateSecurityReport(ctx, SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "server", Status: "received",
		BodyEncrypted: []byte("ciphertext"), BodyAlgorithm: "aes-256-gcm", TokenHash: hex.EncodeToString(tokenHash[:]), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	status, valid, err := db.CheckSecurityStatusToken(ctx, "sec_0123456789abcdef", token, now)
	if err != nil || !valid || status.Status != "received" {
		t.Fatalf("read-only token check = %#v, valid=%t, err=%v", status, valid, err)
	}
	var lastUsed sql.NullString
	if err := db.conn.QueryRowContext(ctx, `SELECT token_last_used FROM security_reports WHERE tracking_id=?`, "sec_0123456789abcdef").Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if lastUsed.Valid {
		t.Fatalf("read-only token check consumed the credential on %s", lastUsed.String)
	}
	if _, valid, err := db.UseSecurityStatusToken(ctx, "sec_0123456789abcdef", token, now); err != nil || !valid {
		t.Fatalf("credential use = valid %t, err=%v", valid, err)
	}
	if _, valid, err := db.CheckSecurityStatusToken(ctx, "sec_0123456789abcdef", token, now); err != nil || valid {
		t.Fatalf("read-only check accepted a consumed credential = %t, err=%v", valid, err)
	}
}

func TestSecurityReportStatusValidation(t *testing.T) {
	for _, status := range []string{"received", "triaged", "confirmed", "patching", "disclosed", "wont_fix"} {
		if !ValidSecurityReportStatus(status) {
			t.Errorf("valid status %q rejected", status)
		}
	}
	for _, status := range []string{"", "open", "closed"} {
		if ValidSecurityReportStatus(status) {
			t.Errorf("invalid status %q accepted", status)
		}
	}
}

func TestSecurityReportUpdateAuditIncludesUnchangedStatus(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.CreateSecurityReport(ctx, SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "server", Status: "received",
		BodyEncrypted: []byte("ciphertext"), BodyAlgorithm: "aes-256-gcm", TokenHash: strings.Repeat("a", 64), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	comment := "Triage started"
	if err := db.UpdateSecurityReport(ctx, "sec_0123456789abcdef", nil, &comment, nil, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var details string
	if err := db.conn.QueryRowContext(ctx, `SELECT details FROM audit_log WHERE action='security.report_updated'`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, `"old_status":"received"`) || !strings.Contains(details, `"new_status":"received"`) {
		t.Fatalf("report update audit omitted the unchanged status: %s", details)
	}
}
