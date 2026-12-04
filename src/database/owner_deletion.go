package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
)

var (
	ErrOwnerTokenNotFound    = errors.New("owner token prefix not found")
	ErrOwnerTokenAmbiguous   = errors.New("owner token prefix is ambiguous")
	ErrOwnerTokenAlreadyGone = errors.New("owner token is already revoked")
)

type OwnerDeletionTarget struct {
	OwnerID       string
	TokenID       string
	TokenKind     string
	TokenPrefix   string
	TokenCount    int
	ResourceCount int
}

type auditOutboxEntry struct {
	ID        string
	EventJSON string
}

// OwnerDeletionTargetByPrefix returns the confirmation details for an exact or
// abbreviated token prefix. ZIP rows are public reference data, not owner data.
func (db *DB) OwnerDeletionTargetByPrefix(ctx context.Context, prefix string) (OwnerDeletionTarget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return findOwnerDeletionTarget(ctx, db.conn, db.tokenIDColumn(), prefix, false)
}

func findOwnerDeletionTarget(ctx context.Context, queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, idColumn, prefix string, includeRevoked bool) (OwnerDeletionTarget, error) {
	if prefix == "" {
		return OwnerDeletionTarget{}, ErrOwnerTokenNotFound
	}
	query := `SELECT ` + idColumn + `,owner_id,kind,token_prefix
		FROM api_tokens WHERE substr(token_prefix,1,?)=?`
	if !includeRevoked {
		query += ` AND revoked_at IS NULL`
	}
	rows, err := queryer.QueryContext(ctx, query+`
		ORDER BY token_prefix LIMIT 2`, len(prefix), prefix)
	if err != nil {
		return OwnerDeletionTarget{}, fmt.Errorf("find owner token prefix: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var target OwnerDeletionTarget
	var count int
	for rows.Next() {
		var id, ownerID, kind, tokenPrefix string
		if err := rows.Scan(&id, &ownerID, &kind, &tokenPrefix); err != nil {
			return OwnerDeletionTarget{}, err
		}
		count++
		if count == 1 {
			target = OwnerDeletionTarget{OwnerID: ownerID, TokenID: id, TokenKind: kind, TokenPrefix: tokenPrefix}
		}
	}
	if err := rows.Err(); err != nil {
		return OwnerDeletionTarget{}, err
	}
	if count == 0 {
		return OwnerDeletionTarget{}, ErrOwnerTokenNotFound
	}
	if count > 1 {
		return OwnerDeletionTarget{}, ErrOwnerTokenAmbiguous
	}
	ownerTokens, err := queryer.QueryContext(ctx, `SELECT 1 FROM api_tokens WHERE owner_id=?`, target.OwnerID)
	if err != nil {
		return OwnerDeletionTarget{}, err
	}
	for ownerTokens.Next() {
		target.TokenCount++
	}
	if err := ownerTokens.Err(); err != nil {
		_ = ownerTokens.Close()
		return OwnerDeletionTarget{}, err
	}
	if err := ownerTokens.Close(); err != nil {
		return OwnerDeletionTarget{}, err
	}
	return target, nil
}

// DeleteOwnerWithAudit removes one owner's rows and stages its required audit
// event in the same transaction. The authoritative file append is then retried
// from audit_outbox until it succeeds.
func (db *DB) DeleteOwnerWithAudit(ctx context.Context, prefix, eventName string) (OwnerDeletionTarget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var target OwnerDeletionTarget
	err := db.Transaction(ctx, 30*time.Second, func(tx *instrumentedTx) error {
		found, err := findOwnerDeletionTarget(ctx, tx, db.tokenIDColumn(), prefix, true)
		if err != nil {
			return err
		}
		target = found
		details := map[string]any{"scope": "owner", "source": "cli", "tokens_deleted": target.TokenCount, "resources_deleted": target.ResourceCount}
		if eventName == "compliance.data_deletion_completed" {
			details["deleted_count"] = target.TokenCount + 1 + target.ResourceCount
			details["anonymized_count"] = 0
		}
		entry := logging.AuditEvent{Event: eventName, Category: eventCategory(eventName), ActorType: "operator", ActorIP: "local", TargetType: "owner", TargetID: target.OwnerID, Details: details, Source: "cli", Success: true}
		if err := stageAuditOutbox(ctx, tx, entry); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM owners WHERE id=?`, target.OwnerID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return OwnerDeletionTarget{}, err
	}
	return target, nil
}

// RevokeTokenWithAudit revokes one linked token or deletes its primary-token
// owner. The mutation and its audit recovery record commit atomically.
func (db *DB) RevokeTokenWithAudit(ctx context.Context, prefix string) (OwnerDeletionTarget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var target OwnerDeletionTarget
	err := db.Transaction(ctx, 30*time.Second, func(tx *instrumentedTx) error {
		found, err := findOwnerDeletionTarget(ctx, tx, db.tokenIDColumn(), prefix, false)
		if err != nil {
			return err
		}
		target = found
		if target.TokenKind == "primary" {
			details := map[string]any{"scope": "owner", "source": "cli", "tokens_deleted": target.TokenCount, "resources_deleted": target.ResourceCount}
			entry := logging.AuditEvent{Event: "token.revoked", Category: "security", ActorType: "operator", ActorIP: "local", TargetType: "owner", TargetID: target.OwnerID, Details: details, Source: "cli", Success: true}
			if err := stageAuditOutbox(ctx, tx, entry); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM owners WHERE id=?`, target.OwnerID)
			return err
		}
		if target.TokenKind != "linked" {
			return errors.New("unsupported token kind")
		}
		details := map[string]any{"scope": "linked", "source": "cli", "owner_id": target.OwnerID, "token_prefix": target.TokenPrefix}
		entry := logging.AuditEvent{Event: "token.revoked", Category: "security", ActorType: "operator", ActorIP: "local", TargetType: "token", TargetID: target.TokenPrefix, Details: details, Source: "cli", Success: true}
		if err := stageAuditOutbox(ctx, tx, entry); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=?,revoked_reason='operator' WHERE `+db.tokenIDColumn()+`=? AND owner_id=? AND kind='linked' AND revoked_at IS NULL`, time.Now().UTC().Unix(), target.TokenID, target.OwnerID)
		if err != nil {
			return err
		}
		return requireChanged(result, nil)
	})
	if err != nil {
		return OwnerDeletionTarget{}, err
	}
	return target, nil
}

func stageAuditOutbox(ctx context.Context, tx *instrumentedTx, event logging.AuditEvent) error {
	operationID, err := NewAPITokenID()
	if err != nil {
		return err
	}
	if event.Details == nil {
		event.Details = make(map[string]any)
	}
	event.Details["operation_id"] = operationID
	encoded, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_outbox(id,event_json) VALUES(?,?)`, operationID, string(encoded))
	return err
}

func eventCategory(event string) string {
	if event == "token.revoked" {
		return "security"
	}
	return "compliance"
}

// FlushAuditOutbox writes staged events to the authoritative append-only file
// before attempting their best-effort database mirror.
func (db *DB) FlushAuditOutbox(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	db.auditOutboxMu.Lock()
	defer db.auditOutboxMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(ctx, `SELECT id,event_json FROM audit_outbox ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	entries := make([]auditOutboxEntry, 0)
	for rows.Next() {
		var entry auditOutboxEntry
		if err := rows.Scan(&entry.ID, &entry.EventJSON); err != nil {
			_ = rows.Close()
			return err
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, pending := range entries {
		var event logging.AuditEvent
		if err := json.Unmarshal([]byte(pending.EventJSON), &event); err != nil {
			return fmt.Errorf("decode pending audit event %s: %w", pending.ID, err)
		}
		auditID, err := logging.AuditRequiredWithID(event)
		if err != nil {
			return err
		}
		if auditID != "" {
			mirrorAuditEvent(ctx, db.conn, event, auditID)
		}
		if _, err := db.conn.ExecContext(ctx, `DELETE FROM audit_outbox WHERE id=?`, pending.ID); err != nil {
			return err
		}
	}
	return nil
}

func mirrorAuditEvent(ctx context.Context, conn *instrumentedSQLDB, event logging.AuditEvent, auditID string) {
	details := event.Details
	if details == nil {
		details = make(map[string]any)
	}
	details["audit_id"] = auditID
	encoded, err := json.Marshal(details)
	if err != nil {
		recordAuditMirrorFailure(event.Event, auditID, err)
		return
	}
	level := "info"
	if !event.Success {
		level = "warn"
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO audit_log(timestamp,level,category,action,source,actor_ip,target_type,target_id,details,success)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, time.Now().UTC().Unix(), level, event.Category, event.Event, nullableAuditValue(event.Source), nullableAuditValue(event.ActorIP), nullableAuditValue(event.TargetType), nullableAuditValue(event.TargetID), string(encoded), event.Success)
	if err != nil {
		recordAuditMirrorFailure(event.Event, auditID, err)
	}
}
