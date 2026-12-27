package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PGPKeyMetadata records the active project PGP key and its publication state.
type PGPKeyMetadata struct {
	Fingerprint         string            `json:"fingerprint"`
	CreatedAt           time.Time         `json:"created_at"`
	ExpiresAt           time.Time         `json:"expires_at"`
	LastRotatedAt       *time.Time        `json:"last_rotated_at,omitempty"`
	KeyserversPublished map[string]string `json:"keyservers_published,omitempty"`
	Revoked             bool              `json:"revoked"`
}

// GetPGPKeyMetadata reads the singleton project PGP metadata row.
func (db *DB) GetPGPKeyMetadata(ctx context.Context) (PGPKeyMetadata, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var metadata PGPKeyMetadata
	var createdAt, expiresAt string
	var lastRotatedAt sql.NullString
	var published string
	var revoked bool
	err := db.conn.QueryRowContext(ctx, `SELECT fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked FROM security_pgp_key_metadata WHERE id=1`).Scan(&metadata.Fingerprint, &createdAt, &expiresAt, &lastRotatedAt, &published, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return PGPKeyMetadata{KeyserversPublished: map[string]string{}}, false, nil
	}
	if err != nil {
		return PGPKeyMetadata{}, false, fmt.Errorf("read project PGP metadata: %w", err)
	}
	if metadata.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return PGPKeyMetadata{}, false, fmt.Errorf("parse project PGP creation time: %w", err)
	}
	if metadata.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt); err != nil {
		return PGPKeyMetadata{}, false, fmt.Errorf("parse project PGP expiry time: %w", err)
	}
	if lastRotatedAt.Valid {
		rotatedAt, parseErr := time.Parse(time.RFC3339Nano, lastRotatedAt.String)
		if parseErr != nil {
			return PGPKeyMetadata{}, false, fmt.Errorf("parse project PGP rotation time: %w", parseErr)
		}
		metadata.LastRotatedAt = &rotatedAt
	}
	if err := json.Unmarshal([]byte(published), &metadata.KeyserversPublished); err != nil {
		return PGPKeyMetadata{}, false, fmt.Errorf("parse project PGP keyserver metadata: %w", err)
	}
	if metadata.KeyserversPublished == nil {
		metadata.KeyserversPublished = map[string]string{}
	}
	metadata.Revoked = revoked
	return metadata, true, nil
}

// SavePGPKeyMetadata transactionally stores the singleton project PGP metadata row.
func (db *DB) SavePGPKeyMetadata(ctx context.Context, metadata PGPKeyMetadata) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if metadata.KeyserversPublished == nil {
		metadata.KeyserversPublished = map[string]string{}
	}
	published, err := json.Marshal(metadata.KeyserversPublished)
	if err != nil {
		return fmt.Errorf("encode project PGP keyserver metadata: %w", err)
	}
	var lastRotatedAt any
	if metadata.LastRotatedAt != nil {
		lastRotatedAt = metadata.LastRotatedAt.UTC().Format(time.RFC3339Nano)
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO security_pgp_key_metadata(id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES(1,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET fingerprint=excluded.fingerprint,created_at=excluded.created_at,expires_at=excluded.expires_at,last_rotated_at=excluded.last_rotated_at,keyservers_published=excluded.keyservers_published,revoked=excluded.revoked`, metadata.Fingerprint, metadata.CreatedAt.UTC().Format(time.RFC3339Nano), metadata.ExpiresAt.UTC().Format(time.RFC3339Nano), lastRotatedAt, string(published), metadata.Revoked)
		return err
	})
}

// MigrateLegacyPGPKeyMetadata stores legacy PGP metadata and removes its app_secrets row atomically.
func (db *DB) MigrateLegacyPGPKeyMetadata(ctx context.Context, metadata PGPKeyMetadata, legacyValue string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if metadata.KeyserversPublished == nil {
		metadata.KeyserversPublished = map[string]string{}
	}
	published, err := json.Marshal(metadata.KeyserversPublished)
	if err != nil {
		return fmt.Errorf("encode legacy project PGP keyserver metadata: %w", err)
	}
	var lastRotatedAt any
	if metadata.LastRotatedAt != nil {
		lastRotatedAt = metadata.LastRotatedAt.UTC().Format(time.RFC3339Nano)
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO security_pgp_key_metadata(id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES(1,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, metadata.Fingerprint, metadata.CreatedAt.UTC().Format(time.RFC3339Nano), metadata.ExpiresAt.UTC().Format(time.RFC3339Nano), lastRotatedAt, string(published), metadata.Revoked)
		if err != nil {
			return fmt.Errorf("migrate legacy project PGP metadata: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name='pgp.metadata' AND value=?`, legacyValue); err != nil {
			return fmt.Errorf("remove migrated project PGP metadata: %w", err)
		}
		return nil
	})
}
