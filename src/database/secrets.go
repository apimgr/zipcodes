package database

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"
)

var generatedSecretNames = []string{"installation_secret", "cookie_signing_key", "csrf_token_secret"}

// InitializeProjectSecrets creates each missing project secret once in a single transaction.
func (db *DB) InitializeProjectSecrets() (map[string][]byte, error) {
	if db.conn.isDegraded() {
		secrets := make(map[string][]byte, len(generatedSecretNames))
		for _, name := range generatedSecretNames {
			persisted, exists, err := db.GetAppSecret(name)
			if err != nil {
				return nil, fmt.Errorf("load %s from degraded mirror: %w", name, err)
			}
			if !exists {
				return nil, fmt.Errorf("generated secret %s is missing from degraded mirror", name)
			}
			value, err := base64.StdEncoding.DecodeString(persisted)
			if err != nil || len(value) != 32 {
				return nil, fmt.Errorf("stored %s is invalid", name)
			}
			secrets[name] = value
		}
		return secrets, nil
	}
	generated := make(map[string]string, len(generatedSecretNames))
	for _, name := range generatedSecretNames {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return nil, fmt.Errorf("generate %s: %w", name, err)
		}
		generated[name] = base64.StdEncoding.EncodeToString(value)
	}

	secrets := make(map[string][]byte, len(generatedSecretNames))
	err := db.conn.Transaction(context.Background(), 10*time.Second, func(tx *instrumentedTx) error {
		for _, name := range generatedSecretNames {
			if _, err := tx.ExecContext(context.Background(), `INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO NOTHING`, name, generated[name], time.Now().UTC().Format(time.RFC3339)); err != nil {
				return fmt.Errorf("store %s: %w", name, err)
			}
			var persisted string
			if err := tx.QueryRowContext(context.Background(), `SELECT value FROM app_secrets WHERE name=?`, name).Scan(&persisted); err != nil {
				return fmt.Errorf("load %s: %w", name, err)
			}
			value, err := base64.StdEncoding.DecodeString(persisted)
			if err != nil || len(value) != 32 {
				return fmt.Errorf("stored %s is invalid", name)
			}
			secrets[name] = value
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("initialize project secrets: %w", err)
	}
	return secrets, nil
}
