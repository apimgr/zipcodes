package app

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
)

func TestAutomaticCSRFSecretRotationPreservesPreviousKeyGrace(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now().UTC()
	if err := rotateDueHMACSecrets(context.Background(), db, rotatedAt, true); err != nil {
		t.Fatal(err)
	}
	current, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil || !found {
		t.Fatalf("read current CSRF secret: found=%t err=%v", found, err)
	}
	previous, found, err := db.GetAppSecret("csrf_token_secret_previous")
	if err != nil || !found {
		t.Fatalf("read previous CSRF secret: found=%t err=%v", found, err)
	}
	oldBytes := initial["csrf_token_secret"]
	oldEncoded := base64.StdEncoding.EncodeToString(oldBytes)
	newBytes, newErr := base64.StdEncoding.DecodeString(current)
	previousBytes, previousErr := base64.StdEncoding.DecodeString(previous)
	if newErr != nil || previousErr != nil || len(oldBytes) != 32 || len(newBytes) != 32 || len(previousBytes) != 32 {
		t.Fatalf("rotated CSRF secret lengths or encoding invalid: current=%v previous=%v", newErr, previousErr)
	}
	if current == oldEncoded || previous != oldEncoded {
		t.Fatal("CSRF rotation did not preserve the old key and install a new key")
	}
	untilValue, found, err := db.GetAppSecret("csrf_token_secret_previous_until")
	if err != nil || !found {
		t.Fatalf("read previous key expiry: found=%t err=%v", found, err)
	}
	until, err := time.Parse(time.RFC3339Nano, untilValue)
	if err != nil || until.Sub(rotatedAt) != 7*24*time.Hour {
		t.Fatalf("previous CSRF key expiry = %q, parsed=%v err=%v", untilValue, until, err)
	}
}

func TestRecoverSecretRotationReencryptsDNSCredentialsAndRefreshesConfig(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(configDir, "server.yml")
	_, err := config.LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := config.SaveAtRestEncryptionKey(secretsPath, oldKey); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := sslmanager.EncryptCredential(oldKey, "dns-provider-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := config.PersistDNSCredentials(map[string]string{"CF_DNS_API_TOKEN": ciphertext}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	warm, err := projectsecurity.EncryptAESGCM(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := projectsecurity.EncryptAESGCM(oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := db.StoreEncryptionKeyRotationRecovery(context.Background(), base64.RawStdEncoding.EncodeToString(warm), base64.RawStdEncoding.EncodeToString(pending), until); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, configDir, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatal("recovery did not refresh the in-memory at-rest key")
	}
	rotated := cfg.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]
	plaintext, err := sslmanager.DecryptCredential(newKey, rotated)
	if err != nil || plaintext != "dns-provider-secret" {
		t.Fatalf("in-memory DNS credential after recovery = %q, %v", plaintext, err)
	}
	persisted, err := config.LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatal("recovered at-rest key was not persisted")
	}
	if got := persisted.Secrets.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]; got != rotated {
		t.Fatal("recovered DNS credential was not persisted alongside the new key")
	}
}
