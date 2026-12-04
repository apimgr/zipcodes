package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrOwnerPrefixNotFound = errors.New("owner token prefix not found")
var ErrOwnerPrefixAmbiguous = errors.New("owner token prefix is ambiguous")

type OwnerDataExport struct {
	Format    int                 `json:"format"`
	Owner     OwnerExportMetadata `json:"owner"`
	Tokens    []OwnerExportToken  `json:"tokens"`
	Resources []any               `json:"resources"`
}

type OwnerExportMetadata struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

type OwnerExportToken struct {
	Prefix     string     `json:"prefix"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Status     string     `json:"status"`
}

// ExportOwnerData returns the owner and safe token metadata selected by an exact
// token prefix. ZIP records are public reference data and are not owner resources.
func (db *DB) ExportOwnerData(ctx context.Context, prefix string, now time.Time) (OwnerDataExport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var result OwnerDataExport
	var ownerCreated, ownerLastSeen int64
	err := db.conn.QueryRowContext(ctx, `SELECT o.id,o.created_at,o.last_seen_at
		FROM owners o JOIN api_tokens t ON t.owner_id=o.id
		WHERE t.token_prefix=?`, prefix).
		Scan(&result.Owner.ID, &ownerCreated, &ownerLastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnerDataExport{}, ErrOwnerPrefixNotFound
	}
	if err != nil {
		return OwnerDataExport{}, fmt.Errorf("find owner by token prefix: %w", err)
	}
	var matches int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(DISTINCT owner_id) FROM api_tokens WHERE token_prefix=?`, prefix).Scan(&matches); err != nil {
		return OwnerDataExport{}, fmt.Errorf("verify owner token prefix: %w", err)
	}
	if matches != 1 {
		return OwnerDataExport{}, ErrOwnerPrefixAmbiguous
	}
	result.Format = 1
	result.Owner.CreatedAt = time.Unix(ownerCreated, 0).UTC()
	result.Owner.LastSeenAt = time.Unix(ownerLastSeen, 0).UTC()
	result.Tokens = make([]OwnerExportToken, 0)
	result.Resources = make([]any, 0)
	rows, err := db.conn.QueryContext(ctx, `SELECT token_prefix,kind,COALESCE(name,''),created_at,last_used_at,expires_at,revoked_at
		FROM api_tokens WHERE owner_id=? ORDER BY token_prefix`, result.Owner.ID)
	if err != nil {
		return OwnerDataExport{}, fmt.Errorf("read owner token metadata: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var token OwnerExportToken
		var created int64
		var lastUsed, expires, revoked sql.NullInt64
		if err := rows.Scan(&token.Prefix, &token.Kind, &token.Name, &created, &lastUsed, &expires, &revoked); err != nil {
			return OwnerDataExport{}, fmt.Errorf("scan owner token metadata: %w", err)
		}
		token.CreatedAt = time.Unix(created, 0).UTC()
		token.LastUsedAt = unixTime(lastUsed)
		token.ExpiresAt = unixTime(expires)
		switch {
		case revoked.Valid:
			token.Status = "revoked"
		case expires.Valid && expires.Int64 <= now.UTC().Unix():
			token.Status = "expired"
		default:
			token.Status = "active"
		}
		result.Tokens = append(result.Tokens, token)
	}
	if err := rows.Err(); err != nil {
		return OwnerDataExport{}, fmt.Errorf("iterate owner token metadata: %w", err)
	}
	return result, nil
}
