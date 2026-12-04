package security

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

func TestLockProjectPGPRespectsContextDeadline(t *testing.T) {
	securityDir := t.TempDir()
	unlock, err := LockProjectPGP(securityDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := LockProjectPGPContext(ctx, securityDir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context lock error = %v, want context deadline", err)
	}
}

func TestProjectKeyGenerationAndSecretProtectionRoundTrip(t *testing.T) {
	secret := bytes.Repeat([]byte{0x3d}, 32)
	generatedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	entity, privateKey, publicKey, err := GenerateProjectKey("Zipcodes Security <security@example.test>", generatedAt)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := ProjectKeyFingerprint(entity)
	if len(fingerprint) != 40 || fingerprint != strings.ToUpper(fingerprint) {
		t.Fatalf("fingerprint = %q; want 40 uppercase hexadecimal characters", fingerprint)
	}
	if !bytes.Contains(publicKey, []byte("BEGIN PGP PUBLIC KEY BLOCK")) {
		t.Fatal("generated public key is not armored")
	}
	encrypted, err := ProtectProjectPrivateKey(secret, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(encrypted, privateKey) || !bytes.Contains(encrypted, []byte("BEGIN PGP PRIVATE KEY BLOCK")) {
		t.Fatal("private key is not encrypted armored material")
	}
	decrypted, err := UnlockProjectPrivateKey(secret, encrypted)
	if err != nil {
		t.Fatal(err)
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(decrypted))
	if err != nil || len(entities) != 1 {
		t.Fatalf("read decrypted private key: entities=%d error=%v", len(entities), err)
	}
	if got := ProjectKeyFingerprint(entities[0]); got != fingerprint {
		t.Fatalf("round-trip fingerprint = %q, want %q", got, fingerprint)
	}
	if _, err := UnlockProjectPrivateKey(bytes.Repeat([]byte{0x7e}, 32), encrypted); err == nil {
		t.Fatal("decryption with the wrong installation secret succeeded")
	}
}

func TestProjectMessageDecryptionAndPublicKeySignature(t *testing.T) {
	secret := bytes.Repeat([]byte{0x5a}, 32)
	entity, privateKey, publicKey, err := GenerateProjectKey("Zipcodes Security <security@example.test>", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := ProtectProjectPrivateKey(secret, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	message := []byte("private vulnerability report")
	encryptedMessage, err := EncryptArmoredToPublicKey(publicKey, message)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := DecryptProjectMessage(secret, encryptedPrivate, encryptedMessage)
	if err != nil || !bytes.Equal(decrypted, message) {
		t.Fatalf("decrypted report = %q, error %v", decrypted, err)
	}
	signature, err := SignProjectPublicKey(secret, encryptedPrivate, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil || len(entities) != 1 {
		t.Fatalf("read project public key: %v", err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(entities, bytes.NewReader(publicKey), bytes.NewReader(signature), nil); err != nil {
		t.Fatalf("verify public key signature: %v", err)
	}
	if ProjectKeyFingerprint(entity) != ProjectKeyFingerprint(entities[0]) {
		t.Fatal("public key fingerprint differs from generated project key")
	}
}

func TestVerifyProjectKeyPair(t *testing.T) {
	secret := bytes.Repeat([]byte{0x2a}, 32)
	entity, privateKey, publicKey, err := GenerateProjectKey("Zipcodes Security <security@example.test>", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := ProtectProjectPrivateKey(secret, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := VerifyProjectKeyPair(secret, encryptedPrivate, publicKey)
	if err != nil || fingerprint != ProjectKeyFingerprint(entity) {
		t.Fatalf("VerifyProjectKeyPair() = %q, %v", fingerprint, err)
	}
	_, _, otherPublic, err := GenerateProjectKey("Zipcodes Security <security@example.test>", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyProjectKeyPair(secret, encryptedPrivate, otherPublic); err == nil {
		t.Fatal("VerifyProjectKeyPair accepted a mismatched public key")
	}
	if _, err := VerifyProjectKeyPair(bytes.Repeat([]byte{0x7e}, 32), encryptedPrivate, publicKey); err == nil {
		t.Fatal("VerifyProjectKeyPair accepted the wrong installation secret")
	}
}
