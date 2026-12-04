package database

import (
	"context"
	"database/sql"
	"time"
)

// APITokenSummary contains only the fields allowed by the operator token list.
type APITokenSummary struct {
	Prefix     string
	Kind       string
	OwnerID    string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	Status     string
}

// ListAPITokenSummaries returns token metadata without credential hashes or
// encrypted token values.
func (db *DB) ListAPITokenSummaries(ctx context.Context, now time.Time) ([]APITokenSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(ctx, `SELECT token_prefix, kind, owner_id, COALESCE(name, ''), created_at, last_used_at, expires_at, revoked_at
		FROM api_tokens ORDER BY token_prefix, kind, owner_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	summaries := make([]APITokenSummary, 0)
	for rows.Next() {
		var summary APITokenSummary
		var created int64
		var lastUsed, expires, revoked sql.NullInt64
		if err := rows.Scan(&summary.Prefix, &summary.Kind, &summary.OwnerID, &summary.Name, &created, &lastUsed, &expires, &revoked); err != nil {
			return nil, err
		}
		summary.CreatedAt = time.Unix(created, 0).UTC()
		summary.LastUsedAt = unixTime(lastUsed)
		switch {
		case revoked.Valid:
			summary.Status = "revoked"
		case expires.Valid && expires.Int64 <= now.UTC().Unix():
			summary.Status = "expired"
		default:
			summary.Status = "active"
		}
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}
