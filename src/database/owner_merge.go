package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
)

var ErrOwnerMergeLinkedTokenLimit = errors.New("owner merge exceeds linked token limit")

type OwnerMergeResult struct {
	SourceOwnerID       string
	TargetOwnerID       string
	SourcePrimaryPrefix string
	TargetPrimaryPrefix string
	LinkedTokensMoved   int
	ResourcesMoved      int
	ActiveLinkedTokens  int
	MaximumLinkedTokens int
	MovedTokenHashes    []string
}

type mergeToken struct {
	id   string
	hash string
	name string
}

// MergeOwnersWithAudit links one owner's tokens into another in one transaction.
func (db *DB) MergeOwnersWithAudit(ctx context.Context, sourceOwnerID, targetOwnerID, targetPrimaryHash, actorIP, userAgent string, maximum int, now time.Time) (OwnerMergeResult, error) {
	result := OwnerMergeResult{SourceOwnerID: sourceOwnerID, TargetOwnerID: targetOwnerID, MaximumLinkedTokens: maximum}
	if sourceOwnerID == "" || targetOwnerID == "" || targetPrimaryHash == "" {
		return result, errors.New("owner merge requires source and target credentials")
	}
	if sourceOwnerID == targetOwnerID {
		return result, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	err := db.Transaction(ctx, 30*time.Second, func(tx *instrumentedTx) error {
		var sourcePrimaryID, sourcePrimaryHash string
		if err := tx.QueryRowContext(ctx, "SELECT "+db.tokenIDColumn()+",token_hash,token_prefix FROM api_tokens WHERE owner_id=? AND kind='primary' AND revoked_at IS NULL", sourceOwnerID).Scan(&sourcePrimaryID, &sourcePrimaryHash, &result.SourcePrimaryPrefix); err != nil {
			return fmt.Errorf("find source primary token: %w", err)
		}
		var targetPrimaryID string
		if err := tx.QueryRowContext(ctx, "SELECT "+db.tokenIDColumn()+",token_prefix FROM api_tokens WHERE owner_id=? AND kind='primary' AND token_hash=? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)", targetOwnerID, targetPrimaryHash, now.UTC().Unix()).Scan(&targetPrimaryID, &result.TargetPrimaryPrefix); err != nil {
			return fmt.Errorf("verify target primary token: %w", err)
		}

		var targetActive, sourceActive int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_tokens WHERE owner_id=? AND kind='linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)", targetOwnerID, now.UTC().Unix()).Scan(&targetActive); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_tokens WHERE owner_id=? AND kind='linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)", sourceOwnerID, now.UTC().Unix()).Scan(&sourceActive); err != nil {
			return err
		}
		result.ActiveLinkedTokens = targetActive + sourceActive + 1
		if maximum > 0 && result.ActiveLinkedTokens > maximum {
			return ErrOwnerMergeLinkedTokenLimit
		}

		targetNames := make(map[string]struct{})
		rows, err := tx.QueryContext(ctx, "SELECT COALESCE(name,'') FROM api_tokens WHERE owner_id=? AND kind='linked'", targetOwnerID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return err
			}
			targetNames[name] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}

		rows, err = tx.QueryContext(ctx, "SELECT "+db.tokenIDColumn()+",token_hash,COALESCE(name,'') FROM api_tokens WHERE owner_id=? AND kind='linked' ORDER BY name,"+db.tokenIDColumn(), sourceOwnerID)
		if err != nil {
			return err
		}
		linked := make([]mergeToken, 0)
		for rows.Next() {
			var token mergeToken
			if err := rows.Scan(&token.id, &token.hash, &token.name); err != nil {
				_ = rows.Close()
				return err
			}
			linked = append(linked, token)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, token := range linked {
			name := uniqueMergeTokenName(token.name, targetNames)
			if _, err := tx.ExecContext(ctx, "UPDATE api_tokens SET owner_id=?,name=? WHERE "+db.tokenIDColumn()+"=? AND owner_id=? AND kind='linked'", targetOwnerID, name, token.id, sourceOwnerID); err != nil {
				return fmt.Errorf("move linked token: %w", err)
			}
			targetNames[name] = struct{}{}
			result.LinkedTokensMoved++
			result.MovedTokenHashes = append(result.MovedTokenHashes, token.hash)
		}
		primaryName := uniqueMergeTokenName("Linked from this browser ("+now.UTC().Format("2006-01-02")+")", targetNames)
		if _, err := tx.ExecContext(ctx, "UPDATE api_tokens SET owner_id=?,kind='linked',scope='read-write',name=?,expires_at=NULL,last_used_at=? WHERE "+db.tokenIDColumn()+"=? AND owner_id=? AND kind='primary'", targetOwnerID, primaryName, now.UTC().Unix(), sourcePrimaryID, sourceOwnerID); err != nil {
			return fmt.Errorf("convert source primary token to linked token: %w", err)
		}
		result.MovedTokenHashes = append(result.MovedTokenHashes, sourcePrimaryHash)
		if _, err := tx.ExecContext(ctx, "UPDATE api_tokens SET last_used_at=? WHERE "+db.tokenIDColumn()+"=? AND owner_id=? AND kind='primary'", now.UTC().Unix(), targetPrimaryID, targetOwnerID); err != nil {
			return fmt.Errorf("record restored primary token use: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE owners SET last_seen_at=? WHERE id=?", now.UTC().Unix(), targetOwnerID); err != nil {
			return fmt.Errorf("record restored owner use: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM owners WHERE id=?", sourceOwnerID); err != nil {
			return fmt.Errorf("delete merged owner: %w", err)
		}
		details := map[string]any{
			"source_owner_id": sourceOwnerID, "target_owner_id": targetOwnerID,
			"source_primary_prefix": result.SourcePrimaryPrefix, "target_primary_prefix": result.TargetPrimaryPrefix,
			"linked_tokens_moved": result.LinkedTokensMoved, "tokens_moved": result.LinkedTokensMoved + 1, "primary_token_moved": true,
			"resources_moved": 0,
		}
		event := logging.AuditEvent{Event: "token.merged", Category: "security", ActorType: "owner", ActorID: sourceOwnerID, ActorIP: actorIP, UserAgent: userAgent, TargetType: "owner", TargetID: targetOwnerID, Details: details, Source: "web", Success: true}
		return stageAuditOutbox(ctx, tx, event)
	})
	if err != nil {
		return result, err
	}
	return result, nil
}

func uniqueMergeTokenName(name string, existing map[string]struct{}) string {
	if name == "" {
		name = "Linked token"
	}
	if _, exists := existing[name]; !exists && len(name) <= 64 {
		return name
	}
	for suffix := 2; ; suffix++ {
		ending := fmt.Sprintf(" (%d)", suffix)
		base := name
		if len(base)+len(ending) > 64 {
			base = strings.TrimRight(base[:64-len(ending)], " ")
		}
		candidate := base + ending
		if _, exists := existing[candidate]; !exists {
			return candidate
		}
	}
}
