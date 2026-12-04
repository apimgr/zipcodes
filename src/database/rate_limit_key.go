package database

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// RateLimitKey derives the non-reversible storage key for one identity and
// endpoint class using the installation secret.
func (db *DB) RateLimitKey(identity, class string) (string, error) {
	secret, err := db.rateLimitSecret()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(identity))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(class))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// RateLimitIdentityKey returns a domain-separated digest used only to group
// the class-specific counter keys for one rate-limit identity.
func (db *DB) RateLimitIdentityKey(identity string) (string, error) {
	secret, err := db.rateLimitSecret()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("rate-limit-identity\x00"))
	_, _ = mac.Write([]byte(identity))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (db *DB) rateLimitSecret() ([]byte, error) {
	encoded, found, err := db.GetAppSecret("installation_secret")
	if err != nil {
		return nil, fmt.Errorf("load installation secret for rate limiting: %w", err)
	}
	if !found {
		if _, err := db.InitializeProjectSecrets(); err != nil {
			return nil, fmt.Errorf("initialize installation secret for rate limiting: %w", err)
		}
		encoded, found, err = db.GetAppSecret("installation_secret")
		if err != nil {
			return nil, fmt.Errorf("reload installation secret for rate limiting: %w", err)
		}
	}
	secret, err := base64.StdEncoding.DecodeString(encoded)
	if !found || err != nil || len(secret) != 32 {
		return nil, fmt.Errorf("installation secret for rate limiting is invalid")
	}
	return secret, nil
}
