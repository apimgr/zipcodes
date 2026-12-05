package database

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// RateLimitKey keeps network identities visible for investigation and derives
// non-network identity keys from the installation secret.
func (db *DB) RateLimitKey(identity, class string) (string, error) {
	if rateLimitIdentityMustRemainVisible(identity) {
		return identity + "|" + class, nil
	}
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

// RateLimitIdentityKey groups class counters by identity while retaining exact
// network addresses and Tor circuit identities.
func (db *DB) RateLimitIdentityKey(identity string) (string, error) {
	if rateLimitIdentityMustRemainVisible(identity) {
		return identity, nil
	}
	secret, err := db.rateLimitSecret()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("rate-limit-identity\x00"))
	_, _ = mac.Write([]byte(identity))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func rateLimitIdentityMustRemainVisible(identity string) bool {
	return strings.HasPrefix(identity, "ip:") || identity == "tor" || strings.HasPrefix(identity, "tor:")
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
