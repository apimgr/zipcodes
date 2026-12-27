package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
)

func (db *DB) RecordAuditEvent(category, action, actorIP, targetType, targetID string, details map[string]any, success bool) error {
	return db.RecordAuditEventFromSource(category, action, "", actorIP, targetType, targetID, details, success)
}

// ComplianceCounts returns aggregate counts only; it never reads owner details.
func (db *DB) ComplianceCounts(ctx context.Context, now time.Time) (owners, resources, activeTokens, openReports int64, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	queries := []struct {
		destination *int64
		query       string
		args        []any
	}{
		{&owners, `SELECT COUNT(*) FROM owners`, nil},
		{&resources, `SELECT COUNT(*) FROM zipcodes`, nil},
		{&activeTokens, `SELECT COUNT(*) FROM api_tokens WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)`, []any{now.UTC().Unix()}},
		{&openReports, `SELECT COUNT(*) FROM security_reports WHERE closed_at IS NULL`, nil},
	}
	for _, item := range queries {
		if err := db.conn.QueryRowContext(ctx, item.query, item.args...).Scan(item.destination); err != nil {
			return 0, 0, 0, 0, err
		}
	}
	return owners, resources, activeTokens, openReports, nil
}

func (db *DB) RecordAuditEventFromSource(category, action, source, actorIP, targetType, targetID string, details map[string]any, success bool) error {
	return db.RecordAuditEventFromSourceWithUserAgent(category, action, source, actorIP, "", targetType, targetID, details, success)
}

func (db *DB) RecordAuditEventFromSourceWithUserAgent(category, action, source, actorIP, userAgent, targetType, targetID string, details map[string]any, success bool) error {
	return db.RecordAuditEventFromSourceWithUserAgentContext(context.Background(), category, action, source, actorIP, userAgent, targetType, targetID, details, success)
}

// RecordAuditEventFromSourceWithUserAgentContext mirrors the event using the caller's deadline.
func (db *DB) RecordAuditEventFromSourceWithUserAgentContext(parent context.Context, category, action, source, actorIP, userAgent, targetType, targetID string, details map[string]any, success bool) error {
	if err := parent.Err(); err != nil {
		return err
	}
	details = logging.SafeAuditDetails(details)
	actorType := "system"
	actorID := ""
	if source != "" || actorIP != "" {
		actorType = "anonymous"
	}
	if source == "cli" || actorIP == "local" {
		actorType = "operator"
	}
	if source == "scheduler" {
		actorType = "system"
	}
	for _, key := range []string{"owner_id", "user_id"} {
		if id, ok := details[key].(string); ok && id != "" {
			actorType, actorID = "owner", id
			break
		}
	}
	auditID, err := logging.AuditWithID(logging.AuditEvent{
		Event: action, Category: category, ActorType: actorType, ActorID: actorID,
		ActorIP: actorIP, UserAgent: userAgent, TargetType: targetType, TargetID: targetID,
		Details: details, Source: source, Success: success,
	})
	if errors.Is(err, logging.ErrAuditFiltered) {
		return nil
	}
	if err != nil {
		return err
	}
	if auditID != "" {
		details["audit_id"] = auditID
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	detailJSON, err := json.Marshal(details)
	if err != nil {
		recordAuditMirrorFailure(action, auditID, err)
		return nil
	}
	level := "info"
	if !success {
		level = "warn"
	}
	_, err = db.conn.ExecContext(ctx, `INSERT INTO audit_log(timestamp, level, category, action, source, actor_ip, target_type, target_id, details, success)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, time.Now().UTC().Unix(), level, category, action, nullableAuditValue(source), nullableAuditValue(actorIP), nullableAuditValue(targetType), nullableAuditValue(targetID), string(detailJSON), success)
	if err != nil && auditID != "" {
		recordAuditMirrorFailure(action, auditID, err)
		return nil
	}
	return err
}

// RecordAuditEventFromSourceContext records a source-attributed event under the caller's deadline.
func (db *DB) RecordAuditEventFromSourceContext(parent context.Context, category, action, source, actorIP, targetType, targetID string, details map[string]any, success bool) error {
	return db.RecordAuditEventFromSourceWithUserAgentContext(parent, category, action, source, actorIP, "", targetType, targetID, details, success)
}

func recordAuditMirrorFailure(action, auditID string, cause error) {
	logging.Event("server", "ERROR audit.mirror_failed event=%s audit_id=%s error=%v", action, auditID, cause)
	_, _ = logging.AuditWithID(logging.AuditEvent{
		Event: "audit.mirror_failed", Category: "audit", Severity: "error", ActorType: "system",
		Details: map[string]any{"event": action, "original_audit_id": auditID}, Success: false,
	})
}

func nullableAuditValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// SetAppSecret stores a server-owned value in the private app_secrets table.
func (db *DB) SetAppSecret(name, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := db.conn.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, name, value, time.Now().UTC().Format(time.RFC3339))
	return err
}

// GetAppSecret reads a server-owned value from app_secrets.
func (db *DB) GetAppSecret(name string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var value string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name=?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err == nil && strings.HasPrefix(value, "enc:v1:") {
		value, err = decryptMirrorSecret(db.conn.cacheEncryptionKey, value)
	}
	return value, err == nil, err
}

// GetAppSecretUpdatedAt returns the persisted update time for a server-owned secret.
func (db *DB) GetAppSecretUpdatedAt(name string) (time.Time, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var updated string
	err := db.conn.QueryRowContext(ctx, `SELECT updated_at FROM app_secrets WHERE name=?`, name).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse %s secret update time", name)
	}
	return parsed, true, nil
}

// ExportAppSecrets returns every server-owned secret for a verified backup.
func (db *DB) ExportAppSecrets() (secrets map[string]string, err error) {
	return db.ExportAppSecretsContext(context.Background())
}

// ExportAppSecretsContext exports app secrets within a bounded caller context.
func (db *DB) ExportAppSecretsContext(parent context.Context) (secrets map[string]string, err error) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(ctx, `SELECT name,value FROM app_secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	secrets = make(map[string]string)
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		if db.conn.isDegraded() {
			value, err = decryptMirrorSecret(db.conn.cacheEncryptionKey, value)
			if err != nil {
				return nil, fmt.Errorf("decrypt mirrored application secret %s: %w", name, err)
			}
		}
		secrets[name] = value
	}
	return secrets, rows.Err()
}

// ReplaceAppSecrets restores the complete app_secrets snapshot in one transaction.
func (db *DB) ReplaceAppSecrets(secrets map[string]string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return db.Write(ctx, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets`); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		for name, value := range secrets {
			if name == "" {
				return errors.New("app secret name must not be empty")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?)`, name, value, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteAppSecret removes a server-owned value from app_secrets.
func (db *DB) DeleteAppSecret(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := db.conn.ExecContext(ctx, `DELETE FROM app_secrets WHERE name=?`, name)
	return err
}
