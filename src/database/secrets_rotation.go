package database

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"log"
	"time"

	projectsecurity "github.com/apimgr/zipcodes/src/security"
)

type encryptedValue struct {
	table  string
	id     string
	column string
	value  []byte
	token  bool
}

// ReencryptAtRest eagerly migrates token and AES-encrypted report values in bounded batches.
func (db *DB) ReencryptAtRest(ctx context.Context, currentKey, previousKey []byte) (int, error) {
	if len(currentKey) != 32 || len(previousKey) != 32 {
		return 0, fmt.Errorf("current and previous encryption keys must be 32 bytes")
	}
	values, err := db.encryptedValues(ctx)
	if err != nil {
		return 0, err
	}
	changed := 0
	for start := 0; start < len(values); start += 500 {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		end := start + 500
		if end > len(values) {
			end = len(values)
		}
		batch := values[start:end]
		updates := make([]encryptedValue, 0, len(batch))
		for _, value := range batch {
			_, err := decryptStoredValue(currentKey, value)
			if err == nil {
				continue
			}
			plain, previousErr := decryptStoredValue(previousKey, value)
			if previousErr != nil {
				log.Printf("security.decrypt_failed table=%s identifier=%s", value.table, value.id)
				return changed, fmt.Errorf("decrypt stored value in %s row %s with current or previous key", value.table, value.id)
			}
			ciphertext, err := encryptStoredValue(currentKey, plain, value.token)
			if err != nil {
				return changed, fmt.Errorf("re-encrypt stored value in %s row %s: %w", value.table, value.id, err)
			}
			value.value = ciphertext
			updates = append(updates, value)
		}
		if len(updates) > 0 {
			err := db.Write(ctx, func(tx *instrumentedTx) error {
				for _, value := range updates {
					query := fmt.Sprintf("UPDATE %s SET %s=? WHERE %s=?", value.table, value.column, db.secretRotationIDColumn(value.table))
					if _, err := tx.ExecContext(ctx, query, value.value, value.id); err != nil {
						return fmt.Errorf("update %s row %s: %w", value.table, value.id, err)
					}
				}
				return nil
			})
			if err != nil {
				return changed, err
			}
			changed += len(updates)
		}
		if end < len(values) {
			select {
			case <-ctx.Done():
				return changed, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return changed, nil
}

func (db *DB) encryptedValues(ctx context.Context) ([]encryptedValue, error) {
	values := make([]encryptedValue, 0)
	queries := []struct {
		table, id, column, query string
		token                    bool
	}{
		{"api_tokens", db.tokenIDColumn(), "token_enc", `SELECT ` + db.tokenIDColumn() + `,token_enc FROM api_tokens WHERE token_enc<>''`, true},
		{"security_reports", "tracking_id", "body_enc", `SELECT tracking_id,body_enc FROM security_reports WHERE body_alg='aes-256-gcm' AND body_enc IS NOT NULL`, false},
		{"security_reports", "tracking_id", "contact_enc", `SELECT tracking_id,contact_enc FROM security_reports WHERE contact_enc IS NOT NULL AND length(contact_enc)>0`, false},
	}
	for _, item := range queries {
		rows, err := db.conn.QueryContext(ctx, item.query)
		if err != nil {
			if item.table == "security_reports" && isMissingSnapshotTable(err) {
				continue
			}
			return nil, fmt.Errorf("read encrypted %s values: %w", item.table, err)
		}
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan encrypted %s value: %w", item.table, err)
			}
			values = append(values, encryptedValue{table: item.table, id: id, column: item.column, value: raw, token: item.token})
		}
		rowsErr, closeErr := rows.Err(), rows.Close()
		if rowsErr != nil || closeErr != nil {
			return nil, fmt.Errorf("read encrypted %s values: %w", item.table, errorsJoin(rowsErr, closeErr))
		}
	}
	return values, nil
}

func (db *DB) secretRotationIDColumn(table string) string {
	if table == "api_tokens" {
		return db.tokenIDColumn()
	}
	return "tracking_id"
}

func decryptStoredValue(key []byte, value encryptedValue) ([]byte, error) {
	ciphertext := value.value
	if value.token {
		decoded, err := base64.RawStdEncoding.DecodeString(string(ciphertext))
		if err != nil {
			return nil, err
		}
		ciphertext = decoded
	}
	return projectsecurity.DecryptAESGCM(key, ciphertext)
}

func encryptStoredValue(key, plaintext []byte, token bool) ([]byte, error) {
	ciphertext, err := projectsecurity.EncryptAESGCM(key, plaintext)
	if err != nil {
		return nil, err
	}
	if token {
		encoded := make([]byte, base64.RawStdEncoding.EncodedLen(len(ciphertext)))
		base64.RawStdEncoding.Encode(encoded, ciphertext)
		return encoded, nil
	}
	return ciphertext, nil
}

// RotateAppSecret atomically stores a grace-period key and replaces its current value.
func (db *DB) RotateAppSecret(ctx context.Context, name, previous, next, until string) error {
	if name == "" || previous == "" || next == "" || until == "" {
		return fmt.Errorf("secret rotation fields are required")
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name=?`, name).Scan(&current); err != nil {
			return fmt.Errorf("read current %s secret for rotation: %w", name, err)
		}
		if current != previous {
			return fmt.Errorf("current %s secret changed during rotation", name)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for key, value := range map[string]string{name + "_previous": previous, name + "_previous_until": until} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, now); err != nil {
				return fmt.Errorf("store previous %s secret: %w", name, err)
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value=?,updated_at=? WHERE name=? AND value=?`, next, now, name, previous)
		if err != nil {
			return fmt.Errorf("persist rotated %s secret: %w", name, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("confirm rotated %s secret: %w", name, err)
		}
		if rows != 1 {
			return fmt.Errorf("current %s secret changed during rotation", name)
		}
		return nil
	})
}

// StoreEncryptionKeyRotationRecovery persists both wrapped sides of an interrupted key swap.
func (db *DB) StoreEncryptionKeyRotationRecovery(ctx context.Context, previousWrapped, pendingWrapped, until string) error {
	if previousWrapped == "" || pendingWrapped == "" || until == "" {
		return fmt.Errorf("encryption-key rotation recovery fields are required")
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		values := map[string]string{"encryption_key_previous": previousWrapped, "encryption_key_previous_until": until, "encryption_key_rotation_pending": pendingWrapped}
		for name, value := range values {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, name, value, now); err != nil {
				return fmt.Errorf("store encryption-key rotation recovery state: %w", err)
			}
		}
		return nil
	})
}

// StoreInstallationSecretRotationRecovery saves the prior and pending root secret atomically.
func (db *DB) StoreInstallationSecretRotationRecovery(ctx context.Context, previous, pending, until string) error {
	if previous == "" || pending == "" || until == "" {
		return fmt.Errorf("installation-secret rotation recovery fields are required")
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		values := map[string]string{"installation_secret_previous": previous, "installation_secret_previous_until": until, "installation_secret_rotation_pending": pending}
		for name, value := range values {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, name, value, now); err != nil {
				return fmt.Errorf("store installation-secret rotation recovery state: %w", err)
			}
		}
		return nil
	})
}

// ReencryptTokenValue replaces matching stored ciphertexts after a grace-key read.
func (db *DB) ReencryptTokenValue(ctx context.Context, oldValue, newValue string) error {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+db.tokenIDColumn()+` FROM api_tokens WHERE token_enc=?`, oldValue)
	if err != nil {
		return fmt.Errorf("find token ciphertext for lazy re-encryption: %w", err)
	}
	ids := make([]string, 0, 1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rowsErr, closeErr := rows.Err(), rows.Close()
	if rowsErr != nil || closeErr != nil {
		return errorsJoin(rowsErr, closeErr)
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_enc=? WHERE `+db.tokenIDColumn()+`=? AND token_enc=?`, newValue, id, oldValue); err != nil {
				log.Printf("security.decrypt_failed table=api_tokens public_id=%s", id)
				return fmt.Errorf("re-encrypt token row %s: %w", id, err)
			}
		}
		return nil
	})
}

// TokenIDsByCiphertext lists row IDs for sanitized decryption-failure reporting.
func (db *DB) TokenIDsByCiphertext(ctx context.Context, ciphertext string) ([]string, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+db.tokenIDColumn()+` FROM api_tokens WHERE token_enc=?`, ciphertext)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]string, 0, 1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ReencryptSecurityContact migrates one contact payload after a previous-key read.
func (db *DB) ReencryptSecurityContact(ctx context.Context, trackingID string, value []byte) error {
	if trackingID == "" || len(value) == 0 {
		return fmt.Errorf("security report and encrypted contact are required")
	}
	return db.Write(ctx, func(tx *instrumentedTx) error {
		result, err := tx.ExecContext(ctx, `UPDATE security_reports SET contact_enc=?,updated_at=? WHERE tracking_id=?`, value, time.Now().UTC().Format(time.RFC3339Nano), trackingID)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// RemoveExpiredPreviousSecret removes recovery rows after callers finish migration.
func (db *DB) RemoveExpiredPreviousSecret(ctx context.Context, name string, now time.Time) (bool, error) {
	var until string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name=?`, name+"_previous_until").Scan(&until)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	expires, err := time.Parse(time.RFC3339Nano, until)
	if err != nil {
		return false, fmt.Errorf("parse %s previous-secret expiry", name)
	}
	if now.Before(expires) {
		return false, nil
	}
	err = db.Write(ctx, func(tx *instrumentedTx) error {
		for _, key := range []string{name + "_previous", name + "_previous_until"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name=?`, key); err != nil {
				return err
			}
		}
		return nil
	})
	return err == nil, err
}

func errorsJoin(first, second error) error {
	if first != nil && second != nil {
		return fmt.Errorf("%v; close: %w", first, second)
	}
	if first != nil {
		return first
	}
	return second
}
