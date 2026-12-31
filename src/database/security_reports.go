package database

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (db *DB) ensureSecurityReportIDWindow(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(security_reports)`)
	if err != nil {
		return err
	}
	hasWindow, required := false, false
	for rows.Next() {
		var position, notNull, primary int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "id_window" {
			hasWindow = true
			required = notNull != 0
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasWindow && required {
		return nil
	}
	return db.conn.Transaction(ctx, migrationDatabaseOperationTimeout, func(tx *instrumentedTx) error {
		if !hasWindow {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE security_reports ADD COLUMN id_window BIGINT`); err != nil {
				return fmt.Errorf("add security_reports.id_window: %w", err)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT tracking_id, created_at FROM security_reports WHERE id_window IS NULL`)
		if err != nil {
			return fmt.Errorf("read security report creation times for id_window: %w", err)
		}
		type pendingWindow struct {
			trackingID string
			window     int64
		}
		updates := make([]pendingWindow, 0)
		for rows.Next() {
			var trackingID string
			var rawCreatedAt any
			if err := rows.Scan(&trackingID, &rawCreatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			createdAt, err := parseSecurityReportCreationTime(rawCreatedAt)
			if err != nil {
				_ = rows.Close()
				return fmt.Errorf("parse security report created_at for %s: %w", trackingID, err)
			}
			seconds := createdAt.Unix()
			window := seconds / 172800
			if seconds < 0 && seconds%172800 != 0 {
				window--
			}
			updates = append(updates, pendingWindow{trackingID: trackingID, window: window})
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, update := range updates {
			if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET id_window=? WHERE tracking_id=? AND id_window IS NULL`, update.window, update.trackingID); err != nil {
				return fmt.Errorf("backfill security_reports.id_window for %s: %w", update.trackingID, err)
			}
		}
		return nil
	})
}

func parseSecurityReportCreationTime(value any) (time.Time, error) {
	if timestamp, ok := value.(time.Time); ok {
		return timestamp.UTC(), nil
	}
	var text string
	switch typed := value.(type) {
	case string:
		text = typed
	case []byte:
		text = string(typed)
	case int64:
		return time.Unix(typed, 0).UTC(), nil
	default:
		return time.Time{}, fmt.Errorf("unsupported timestamp type %T", value)
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, text, time.UTC); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported UTC timestamp %q", text)
}

type SecurityStatus struct {
	Status         string
	Comment        string
	DisclosureDate sql.NullString
}

type SecurityThanksEntry struct {
	Credit      string
	Severity    string
	DisclosedOn string
}

// SecurityReportRecord contains the encrypted operator-facing report record.
// Callers must never print BodyEncrypted or ContactEncrypted as plaintext.
type SecurityReportRecord struct {
	TrackingID         string
	Severity           string
	Component          string
	Status             string
	BodyEncrypted      []byte
	BodyAlgorithm      string
	ContactEncrypted   []byte
	ResearcherLanguage string
	CreditPreference   string
	CreditName         sql.NullString
	CVERequested       bool
	ResearcherComment  string
	DisclosureDate     sql.NullString
	CreatedAt          time.Time
	UpdatedAt          time.Time
	ClosedAt           sql.NullTime
}

// CleanupSecurityReports removes only closed reports whose retention window ended.
func (db *DB) CleanupSecurityReports(ctx context.Context, closedBefore time.Time) (int64, error) {
	if closedBefore.IsZero() {
		return 0, fmt.Errorf("security report retention cutoff is required")
	}
	var deleted int64
	err := db.Write(ctx, func(tx *instrumentedTx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM security_reports WHERE closed_at IS NOT NULL AND closed_at<?`, closedBefore.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		return err
	})
	return deleted, err
}

// ReencryptPGPSecurityReports updates every PGP-encrypted report and commits key metadata atomically.
func (db *DB) ReencryptPGPSecurityReports(ctx context.Context, reencrypt func([]byte) ([]byte, error), metadata PGPKeyMetadata) error {
	if reencrypt == nil {
		return fmt.Errorf("PGP report re-encryption function is required")
	}
	if metadata.Fingerprint == "" {
		return fmt.Errorf("PGP key metadata is required")
	}
	if metadata.KeyserversPublished == nil {
		metadata.KeyserversPublished = map[string]string{}
	}
	published, err := json.Marshal(metadata.KeyserversPublished)
	if err != nil {
		return fmt.Errorf("encode rotated project PGP keyserver metadata: %w", err)
	}
	var lastRotatedAt any
	if metadata.LastRotatedAt != nil {
		lastRotatedAt = metadata.LastRotatedAt.UTC().Format(time.RFC3339Nano)
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT tracking_id,body_enc FROM security_reports WHERE body_alg='pgp' ORDER BY tracking_id`)
		if err != nil {
			return fmt.Errorf("read PGP security reports: %w", err)
		}
		type reportBody struct {
			trackingID string
			body       []byte
		}
		bodies := make([]reportBody, 0)
		for rows.Next() {
			var body reportBody
			if err := rows.Scan(&body.trackingID, &body.body); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan PGP security report: %w", err)
			}
			bodies = append(bodies, body)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate PGP security reports: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close PGP security reports: %w", err)
		}
		for _, body := range bodies {
			encrypted, err := reencrypt(body.body)
			if err != nil {
				return fmt.Errorf("re-encrypt security report %s: %w", body.trackingID, err)
			}
			if len(encrypted) == 0 {
				return fmt.Errorf("re-encrypt security report %s returned an empty body", body.trackingID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET body_enc=?,updated_at=? WHERE tracking_id=? AND body_alg='pgp'`, encrypted, time.Now().UTC().Format(time.RFC3339Nano), body.trackingID); err != nil {
				return fmt.Errorf("update security report %s: %w", body.trackingID, err)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO security_pgp_key_metadata(id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES(1,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET fingerprint=excluded.fingerprint,created_at=excluded.created_at,expires_at=excluded.expires_at,last_rotated_at=excluded.last_rotated_at,keyservers_published=excluded.keyservers_published,revoked=excluded.revoked`, metadata.Fingerprint, metadata.CreatedAt.UTC().Format(time.RFC3339Nano), metadata.ExpiresAt.UTC().Format(time.RFC3339Nano), lastRotatedAt, string(published), metadata.Revoked)
		if err != nil {
			return fmt.Errorf("store rotated project PGP metadata: %w", err)
		}
		return nil
	})
}

// FirstPGPSecurityReportBody returns one encrypted body for rotation recovery.
func (db *DB) FirstPGPSecurityReportBody(ctx context.Context) ([]byte, bool, error) {
	var body []byte
	err := db.conn.QueryRowContext(ctx, `SELECT body_enc FROM security_reports WHERE body_alg='pgp' ORDER BY tracking_id LIMIT 1`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return body, err == nil, err
}

// ListSecurityReports returns report metadata without encrypted report bodies.
func (db *DB) ListSecurityReports(ctx context.Context, status string) ([]SecurityReportRecord, error) {
	query := `SELECT tracking_id,severity,component,status,credit_pref,credit_name,researcher_comment,disclosure_date,created_at,updated_at,closed_at
		FROM security_reports`
	args := []any{}
	if status != "" {
		query += ` WHERE status=?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC,tracking_id DESC`
	rows, err := db.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	reports := make([]SecurityReportRecord, 0)
	for rows.Next() {
		var report SecurityReportRecord
		var created, updated string
		var closed sql.NullString
		if err := rows.Scan(&report.TrackingID, &report.Severity, &report.Component, &report.Status, &report.CreditPreference, &report.CreditName, &report.ResearcherComment, &report.DisclosureDate, &created, &updated, &closed); err != nil {
			return nil, err
		}
		if report.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, fmt.Errorf("parse security report creation time")
		}
		if report.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
			return nil, fmt.Errorf("parse security report update time")
		}
		if closed.Valid {
			closedTime, parseErr := time.Parse(time.RFC3339Nano, closed.String)
			if parseErr != nil {
				return nil, fmt.Errorf("parse security report close time")
			}
			report.ClosedAt = sql.NullTime{Time: closedTime, Valid: true}
		}
		reports = append(reports, report)
	}
	return reports, rows.Err()
}

// GetSecurityReport returns one report including its encrypted export payload.
func (db *DB) GetSecurityReport(ctx context.Context, trackingID string) (SecurityReportRecord, error) {
	var report SecurityReportRecord
	var created, updated string
	var closed sql.NullString
	err := db.conn.QueryRowContext(ctx, `SELECT tracking_id,severity,component,status,body_enc,body_alg,contact_enc,researcher_language,credit_pref,credit_name,cve_requested,researcher_comment,disclosure_date,created_at,updated_at,closed_at
		FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&report.TrackingID, &report.Severity, &report.Component, &report.Status, &report.BodyEncrypted, &report.BodyAlgorithm, &report.ContactEncrypted, &report.ResearcherLanguage, &report.CreditPreference, &report.CreditName, &report.CVERequested, &report.ResearcherComment, &report.DisclosureDate, &created, &updated, &closed)
	if err != nil {
		return SecurityReportRecord{}, err
	}
	if report.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return SecurityReportRecord{}, fmt.Errorf("parse security report creation time")
	}
	if report.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return SecurityReportRecord{}, fmt.Errorf("parse security report update time")
	}
	if closed.Valid {
		closedTime, parseErr := time.Parse(time.RFC3339Nano, closed.String)
		if parseErr != nil {
			return SecurityReportRecord{}, fmt.Errorf("parse security report close time")
		}
		report.ClosedAt = sql.NullTime{Time: closedTime, Valid: true}
	}
	return report, nil
}

// UpdateSecurityReport applies only supplied metadata fields and records disclosure credit atomically.
func (db *DB) UpdateSecurityReport(ctx context.Context, trackingID string, status, comment, disclosureDate, severity *string, now time.Time) error {
	if trackingID == "" || status == nil && comment == nil && disclosureDate == nil && severity == nil {
		return fmt.Errorf("security report update has no changes")
	}
	if status != nil && !validSecurityReportStatus(*status) {
		return fmt.Errorf("invalid security report status")
	}
	if severity != nil && !validSecurityReportSeverity(*severity) {
		return fmt.Errorf("invalid security report severity")
	}
	if disclosureDate != nil && *disclosureDate != "" {
		if _, err := time.Parse("2006-01-02", *disclosureDate); err != nil {
			return fmt.Errorf("invalid security report disclosure date")
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var oldStatus, creditPreference string
	var creditName sql.NullString
	err := db.Write(ctx, func(tx *instrumentedTx) error {
		if err := tx.QueryRowContext(ctx, `SELECT status,credit_pref,credit_name FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&oldStatus, &creditPreference, &creditName); err != nil {
			return err
		}
		if status != nil && !canAdvanceSecurityStatus(oldStatus, *status) {
			return fmt.Errorf("security report status cannot move backward")
		}
		sets := []string{"updated_at=?"}
		args := []any{now.UTC().Format(time.RFC3339Nano)}
		if status != nil {
			sets = append(sets, "status=?")
			args = append(args, *status)
			if (*status == "disclosed" || *status == "wont_fix") && oldStatus != "disclosed" && oldStatus != "wont_fix" {
				sets = append(sets, "closed_at=?")
				args = append(args, now.UTC().Format(time.RFC3339Nano))
			}
		}
		if comment != nil {
			if len(*comment) > 2000 {
				return fmt.Errorf("security report comment exceeds 2000 characters")
			}
			sets = append(sets, "researcher_comment=?")
			args = append(args, strings.TrimSpace(*comment))
		}
		if disclosureDate != nil {
			var value any
			if *disclosureDate != "" {
				value = *disclosureDate
			}
			sets = append(sets, "disclosure_date=?")
			args = append(args, value)
		}
		if severity != nil {
			sets = append(sets, "severity=?")
			args = append(args, *severity)
		}
		args = append(args, trackingID)
		result, err := tx.ExecContext(ctx, `UPDATE security_reports SET `+strings.Join(sets, ",")+` WHERE tracking_id=?`, args...)
		if err != nil {
			return err
		}
		if affected, err := result.RowsAffected(); err != nil || affected != 1 {
			if err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		if status != nil && *status == "disclosed" && oldStatus != "disclosed" && creditPreference != "no" {
			credit := ""
			if creditName.Valid {
				credit = creditName.String
			}
			if creditPreference == "anon" || credit == "" {
				var anonymous int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM security_thanks WHERE credit LIKE 'Anonymous Researcher #%'`).Scan(&anonymous); err != nil {
					return err
				}
				credit = fmt.Sprintf("Anonymous Researcher #%d", anonymous+1)
			}
			var currentSeverity string
			if severity != nil {
				currentSeverity = *severity
			} else if err := tx.QueryRowContext(ctx, `SELECT severity FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&currentSeverity); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO security_thanks(tracking_id,credit,severity,disclosed_on) VALUES(?,?,?,?)`, trackingID, credit, currentSeverity, now.UTC().Format("2006-01-02"))
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	newStatus := oldStatus
	if status != nil {
		newStatus = *status
	}
	details := map[string]any{"old_status": oldStatus, "new_status": newStatus}
	if err := db.RecordAuditEvent("security", "security.report_updated", "", "security_report", trackingID, details, true); err != nil {
		return fmt.Errorf("record security report update: %w", err)
	}
	return nil
}

func validSecurityReportStatus(status string) bool {
	switch status {
	case "received", "triaged", "confirmed", "patching", "disclosed", "wont_fix":
		return true
	default:
		return false
	}
}

// ValidSecurityReportStatus reports whether a status is part of the public contract.
func ValidSecurityReportStatus(status string) bool {
	return validSecurityReportStatus(status)
}

func validSecurityReportSeverity(severity string) bool {
	switch severity {
	case "critical", "high", "medium", "low", "informational":
		return true
	default:
		return false
	}
}

func canAdvanceSecurityStatus(old, next string) bool {
	if old == next {
		return true
	}
	if old == "disclosed" || old == "wont_fix" {
		return false
	}
	if next == "wont_fix" {
		return true
	}
	order := map[string]int{"received": 0, "triaged": 1, "confirmed": 2, "patching": 3, "disclosed": 4}
	oldOrder, oldOK := order[old]
	nextOrder, nextOK := order[next]
	return oldOK && nextOK && nextOrder >= oldOrder
}

// UseSecurityStatusToken consumes the emailed status credential at most once per UTC day.
func (db *DB) UseSecurityStatusToken(ctx context.Context, trackingID, token string, now time.Time) (SecurityStatus, bool, error) {
	tokenBytes, err := hex.DecodeString(token)
	if err != nil || len(tokenBytes) != 32 {
		return SecurityStatus{}, false, nil
	}
	provided := sha256.Sum256(tokenBytes)
	var status SecurityStatus
	valid := false
	day := now.UTC().Format("2006-01-02")
	err = db.conn.Transaction(ctx, 10*time.Second, func(tx *instrumentedTx) error {
		var tokenHash string
		var lastUsed, closedAt sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT token_hash,status,researcher_comment,disclosure_date,token_last_used,closed_at FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&tokenHash, &status.Status, &status.Comment, &status.DisclosureDate, &lastUsed, &closedAt); err != nil {
			if err == sql.ErrNoRows {
				return nil
			}
			return err
		}
		stored, err := hex.DecodeString(tokenHash)
		if err != nil || len(stored) != len(provided) || subtle.ConstantTimeCompare(stored, provided[:]) != 1 {
			return nil
		}
		if lastUsed.Valid && lastUsed.String == day {
			return nil
		}
		if closedAt.Valid {
			closed, parseErr := time.Parse(time.RFC3339Nano, closedAt.String)
			if parseErr != nil {
				return fmt.Errorf("parse security report close time")
			}
			if now.UTC().After(closed.Add(30 * 24 * time.Hour)) {
				return nil
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET token_last_used=? WHERE tracking_id=?`, day, trackingID); err != nil {
			return err
		}
		valid = true
		return nil
	})
	if err != nil {
		return SecurityStatus{}, false, err
	}
	return status, valid, nil
}

// CheckSecurityStatusToken validates an emailed status credential without consuming it.
func (db *DB) CheckSecurityStatusToken(ctx context.Context, trackingID, token string, now time.Time) (SecurityStatus, bool, error) {
	tokenBytes, err := hex.DecodeString(token)
	if err != nil || len(tokenBytes) != 32 {
		return SecurityStatus{}, false, nil
	}
	provided := sha256.Sum256(tokenBytes)
	var status SecurityStatus
	var tokenHash string
	var lastUsed, closedAt sql.NullString
	err = db.conn.QueryRowContext(ctx, `SELECT token_hash,status,researcher_comment,disclosure_date,token_last_used,closed_at FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&tokenHash, &status.Status, &status.Comment, &status.DisclosureDate, &lastUsed, &closedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SecurityStatus{}, false, nil
	}
	if err != nil {
		return SecurityStatus{}, false, err
	}
	stored, err := hex.DecodeString(tokenHash)
	if err != nil || len(stored) != len(provided) || subtle.ConstantTimeCompare(stored, provided[:]) != 1 {
		return SecurityStatus{}, false, nil
	}
	if lastUsed.Valid && lastUsed.String == now.UTC().Format("2006-01-02") {
		return SecurityStatus{}, false, nil
	}
	if closedAt.Valid {
		closed, parseErr := time.Parse(time.RFC3339Nano, closedAt.String)
		if parseErr != nil {
			return SecurityStatus{}, false, fmt.Errorf("parse security report close time")
		}
		if now.UTC().After(closed.Add(30 * 24 * time.Hour)) {
			return SecurityStatus{}, false, nil
		}
	}
	return status, true, nil
}

// ListSecurityThanks returns only the public acknowledgments, newest first.
func (db *DB) ListSecurityThanks(ctx context.Context) ([]SecurityThanksEntry, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT credit,severity,disclosed_on FROM security_thanks ORDER BY disclosed_on DESC, tracking_id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	entries := make([]SecurityThanksEntry, 0)
	for rows.Next() {
		var entry SecurityThanksEntry
		if err := rows.Scan(&entry.Credit, &entry.Severity, &entry.DisclosedOn); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
