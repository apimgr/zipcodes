package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

var ErrLinkedTokenLimit = errors.New("maximum linked token count reached")

type APIToken struct {
	ID            string     `json:"id"`
	OwnerID       string     `json:"-"`
	Kind          string     `json:"kind"`
	Name          string     `json:"name"`
	Scope         string     `json:"scope"`
	TokenHash     string     `json:"-"`
	TokenPrefix   string     `json:"-"`
	TokenLast4    string     `json:"-"`
	TokenMasked   string     `json:"token_masked"`
	TokenEnc      string     `json:"-"`
	CreatedAt     time.Time  `json:"created_at"`
	RotatedAt     *time.Time `json:"-"`
	ExpiresAt     *time.Time `json:"expires_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	RevokedAt     *time.Time `json:"-"`
	RevokedReason string     `json:"-"`
	Status        string     `json:"status"`
}

// NewAPITokenID creates the public UUID v7 identifier used by token routes and JSON.
func NewAPITokenID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("generate API token ID: %w", err)
	}
	milliseconds := uint64(time.Now().UTC().UnixMilli())
	id[0] = byte(milliseconds >> 40)
	id[1] = byte(milliseconds >> 32)
	id[2] = byte(milliseconds >> 24)
	id[3] = byte(milliseconds >> 16)
	id[4] = byte(milliseconds >> 8)
	id[5] = byte(milliseconds)
	id[6] = (id[6] & 0x0f) | 0x70
	id[8] = (id[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(id[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func (db *DB) CreateOwnerWithPrimaryToken(ownerID string, token APIToken) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if token.ID == "" {
		var err error
		token.ID, err = NewAPITokenID()
		if err != nil {
			return err
		}
	}
	return db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO owners(id) VALUES(?)`, ownerID); err != nil {
			return err
		}
		return insertAPIToken(ctx, tx, ownerID, token, db.legacyTokenIDs)
	})
}

func (db *DB) CreateLinkedToken(ownerID string, token APIToken) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if token.ID == "" {
		var err error
		token.ID, err = NewAPITokenID()
		if err != nil {
			return "", err
		}
	}
	token.Scope = normalizedTokenScope(token.Kind, token.Scope)
	err := insertAPIToken(ctx, db.conn, ownerID, token, db.legacyTokenIDs)
	return token.ID, err
}

func (db *DB) CreateLinkedTokenLimited(ownerID string, token APIToken, maximum int, now time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if token.ID == "" {
		var err error
		token.ID, err = NewAPITokenID()
		if err != nil {
			return "", err
		}
	}
	token.Scope = normalizedTokenScope(token.Kind, token.Scope)
	err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`, ownerID, now.Unix()).Scan(&active); err != nil {
			return err
		}
		if maximum > 0 && active >= maximum {
			return ErrLinkedTokenLimit
		}
		return insertAPIToken(ctx, tx, ownerID, token, db.legacyTokenIDs)
	})
	if err != nil {
		return "", err
	}
	return token.ID, nil
}

func insertAPIToken(ctx context.Context, executor sqlExecutor, ownerID string, token APIToken, legacyIntegerID bool) error {
	if token.ID == "" {
		var err error
		token.ID, err = NewAPITokenID()
		if err != nil {
			return err
		}
	}
	token.Scope = normalizedTokenScope(token.Kind, token.Scope)
	if legacyIntegerID {
		_, err := executor.ExecContext(ctx, `INSERT INTO api_tokens(public_id, owner_id, kind, name, scope, token_hash, token_prefix, token_last4, token_enc, expires_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, token.ID, ownerID, token.Kind, nullableString(token.Name), token.Scope, token.TokenHash, token.TokenPrefix, token.TokenLast4, token.TokenEnc, nullableUnix(token.ExpiresAt))
		return err
	}
	_, err := executor.ExecContext(ctx, `INSERT INTO api_tokens(id, owner_id, kind, name, scope, token_hash, token_prefix, token_last4, token_enc, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, token.ID, ownerID, token.Kind, nullableString(token.Name), token.Scope, token.TokenHash, token.TokenPrefix, token.TokenLast4, token.TokenEnc, nullableUnix(token.ExpiresAt))
	return err
}

func normalizedTokenScope(kind, scope string) string {
	if kind == "primary" {
		return "global"
	}
	if scope == "read" || scope == "read-write" {
		return scope
	}
	return "read-write"
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableUnix(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.Unix()
}

func (db *DB) APITokenByHash(hash string) (*APIToken, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return scanAPIToken(db.conn.QueryRowContext(ctx, db.tokenSelect()+` WHERE token_hash = ?`, hash))
}

// APITokenPrefixExists reports whether a stored token prefix begins with prefix.
func (db *DB) APITokenPrefixExists(prefix string) (bool, error) {
	if len(prefix) != 8 {
		return false, fmt.Errorf("API token prefix must contain 8 characters")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var exists bool
	err := db.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM api_tokens WHERE substr(token_prefix, 1, 8) = ?)`, prefix).Scan(&exists)
	return exists, err
}

func (db *DB) APITokenByID(ownerID, id string) (*APIToken, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return scanAPIToken(db.conn.QueryRowContext(ctx, db.tokenSelect()+` WHERE owner_id = ? AND `+db.tokenIDColumn()+` = ?`, ownerID, id))
}

func (db *DB) ListAPITokens(ownerID string) ([]APIToken, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(ctx, db.tokenSelect()+` WHERE owner_id = ? ORDER BY kind, created_at, `+db.tokenIDColumn(), ownerID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tokens := make([]APIToken, 0)
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, *token)
	}
	return tokens, rows.Err()
}

func (db *DB) tokenIDColumn() string {
	if db.legacyTokenIDs {
		return "public_id"
	}
	return "id"
}

func (db *DB) tokenSelect() string {
	return `SELECT ` + db.tokenIDColumn() + ` AS id, owner_id, kind, COALESCE(name,''), scope, token_hash, token_prefix, token_last4, token_enc, created_at, rotated_at, expires_at, last_used_at, revoked_at, COALESCE(revoked_reason,'') FROM api_tokens`
}

type rowScanner interface {
	Scan(...any) error
}

func scanAPIToken(row rowScanner) (*APIToken, error) {
	var token APIToken
	var created int64
	var rotated, expires, lastUsed, revoked sql.NullInt64
	if err := row.Scan(&token.ID, &token.OwnerID, &token.Kind, &token.Name, &token.Scope, &token.TokenHash, &token.TokenPrefix, &token.TokenLast4, &token.TokenEnc, &created, &rotated, &expires, &lastUsed, &revoked, &token.RevokedReason); err != nil {
		return nil, err
	}
	token.CreatedAt = time.Unix(created, 0).UTC()
	token.RotatedAt = unixTime(rotated)
	token.ExpiresAt = unixTime(expires)
	token.LastUsedAt = unixTime(lastUsed)
	token.RevokedAt = unixTime(revoked)
	token.TokenMasked = "own_..." + token.TokenLast4
	return &token, nil
}

func unixTime(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	result := time.Unix(value.Int64, 0).UTC()
	return &result
}

func (db *DB) TouchAPIToken(id string, now time.Time) error {
	db.queueTokenTouch(id, now)
	return nil
}

func (db *DB) ActiveAPITokenCounts(now time.Time) (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var primary, linked int
	query := `SELECT kind, COUNT(*) FROM api_tokens WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?) GROUP BY kind`
	rows, err := db.conn.QueryContext(ctx, query, now.Unix())
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return 0, 0, err
		}
		switch kind {
		case "primary":
			primary = count
		case "linked":
			linked = count
		}
	}
	return primary, linked, rows.Err()
}

func (db *DB) ConnectionStats() (int, int) {
	stats := db.conn.Stats()
	return stats.OpenConnections, stats.InUse
}

func (db *DB) ReplaceAPIToken(id string, hash, prefix, last4, encrypted string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := db.conn.ExecContext(ctx, `UPDATE api_tokens SET token_hash = ?, token_prefix = ?, token_last4 = ?, token_enc = ?, rotated_at = ? WHERE `+db.tokenIDColumn()+` = ? AND revoked_at IS NULL`, hash, prefix, last4, encrypted, now.Unix(), id)
	return requireChanged(result, err)
}

func (db *DB) UpdateLinkedToken(ownerID, id string, name string, expiresAt *time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := db.conn.ExecContext(ctx, `UPDATE api_tokens SET name = ?, expires_at = ? WHERE owner_id = ? AND `+db.tokenIDColumn()+` = ? AND kind = 'linked' AND revoked_at IS NULL`, name, nullableUnix(expiresAt), ownerID, id)
	return requireChanged(result, err)
}

func (db *DB) RevokeLinkedToken(ownerID, id string, reason string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := db.conn.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ?, revoked_reason = ? WHERE owner_id = ? AND `+db.tokenIDColumn()+` = ? AND kind = 'linked' AND revoked_at IS NULL`, now.Unix(), reason, ownerID, id)
	return requireChanged(result, err)
}

func (db *DB) DeleteOwner(ownerID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE owner_id = ?`, ownerID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM owners WHERE id = ?`, ownerID)
		return requireChanged(result, err)
	})
}

// PurgeIdleOwners removes expired anonymous owners; ZIP records are public system data and are not owner resources.
func (db *DB) PurgeIdleOwners(ctx context.Context, unusedBefore time.Time) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var deleted int64
	err := db.Transaction(ctx, 10*time.Second, func(tx *instrumentedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM owners WHERE id <> 'system' AND last_seen_at < ?`, unusedBefore.UTC().Unix())
		if err != nil {
			return err
		}
		var owners []string
		for rows.Next() {
			var ownerID string
			if err := rows.Scan(&ownerID); err != nil {
				_ = rows.Close()
				return err
			}
			owners = append(owners, ownerID)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, ownerID := range owners {
			if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE owner_id = ?`, ownerID); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `DELETE FROM owners WHERE id = ?`, ownerID)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			deleted += count
		}
		return nil
	})
	return deleted, err
}

func requireChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (token APIToken) ActiveAt(now time.Time) bool {
	return token.RevokedAt == nil && (token.ExpiresAt == nil || token.ExpiresAt.After(now))
}

func (db *DB) CountOwnerTokens(ownerID string) (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var tokens int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ?`, ownerID).Scan(&tokens); err != nil {
		return 0, 0, err
	}
	return tokens, 0, nil
}

func (db *DB) CountActiveLinkedTokens(ownerID string, now time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var count int
	err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`, ownerID, now.Unix()).Scan(&count)
	return count, err
}
