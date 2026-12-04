package security

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gofrs/flock"
)

// LockProjectPGP serializes key rotation against report submissions across processes.
func LockProjectPGP(securityDir string) (func(), error) {
	return LockProjectPGPContext(context.Background(), securityDir)
}

func LockProjectPGPContext(ctx context.Context, securityDir string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		return nil, fmt.Errorf("create project security directory: %w", err)
	}
	if err := os.Chmod(securityDir, 0o700); err != nil {
		return nil, fmt.Errorf("secure project security directory: %w", err)
	}
	lock := flock.New(filepath.Join(securityDir, ".pgp.lock"))
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("lock project PGP key: %w", err)
		}
		locked, err := lock.TryLock()
		if err != nil {
			return nil, fmt.Errorf("lock project PGP key: %w", err)
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("lock project PGP key: %w", ctx.Err())
		case <-ticker.C:
		}
	}
	if err := os.Chmod(lock.Path(), 0o600); err != nil {
		_ = lock.Unlock()
		return nil, fmt.Errorf("secure project PGP lock: %w", err)
	}
	return func() { _ = lock.Unlock() }, nil
}

// GenerateProjectKey creates a two-year Ed25519/Curve25519 OpenPGP keypair.
func GenerateProjectKey(identity string, now time.Time) (*openpgp.Entity, []byte, []byte, error) {
	config := &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519, Time: func() time.Time { return now }, KeyLifetimeSecs: uint32((2 * 365 * 24 * time.Hour).Seconds())}
	name, email := identity, ""
	if open := strings.LastIndex(identity, " <"); open >= 0 && strings.HasSuffix(identity, ">") {
		name = identity[:open]
		email = identity[open+2 : len(identity)-1]
	}
	entity, err := openpgp.NewEntity(name, "", email, config)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generate project OpenPGP key: %w", err)
	}
	var private bytes.Buffer
	privateWriter, err := armor.Encode(&private, openpgp.PrivateKeyType, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("armor project private key: %w", err)
	}
	if err := entity.SerializePrivate(privateWriter, config); err != nil {
		_ = privateWriter.Close()
		return nil, nil, nil, fmt.Errorf("serialize project private key: %w", err)
	}
	if err := privateWriter.Close(); err != nil {
		return nil, nil, nil, fmt.Errorf("finish project private key: %w", err)
	}
	var public bytes.Buffer
	publicWriter, err := armor.Encode(&public, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("armor project public key: %w", err)
	}
	if err := entity.Serialize(publicWriter); err != nil {
		_ = publicWriter.Close()
		return nil, nil, nil, fmt.Errorf("serialize project public key: %w", err)
	}
	if err := publicWriter.Close(); err != nil {
		return nil, nil, nil, fmt.Errorf("finish project public key: %w", err)
	}
	return entity, private.Bytes(), public.Bytes(), nil
}

// ProtectProjectPrivateKey encrypts armored private key material with a
// purpose-derived passphrase rooted in the installation secret.
func ProtectProjectPrivateKey(installationSecret, privateKey []byte) ([]byte, error) {
	if len(installationSecret) != 32 {
		return nil, fmt.Errorf("installation secret must contain 32 bytes")
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(privateKey))
	if err != nil || len(entities) != 1 {
		return nil, fmt.Errorf("invalid project private key")
	}
	passphrase := deriveProjectPGPPassphrase(installationSecret)
	if err := entities[0].EncryptPrivateKeys(passphrase, nil); err != nil {
		return nil, fmt.Errorf("encrypt project private key: %w", err)
	}
	var output bytes.Buffer
	writer, err := armor.Encode(&output, openpgp.PrivateKeyType, nil)
	if err != nil {
		return nil, fmt.Errorf("armor encrypted project private key: %w", err)
	}
	if err := entities[0].SerializePrivateWithoutSigning(writer, nil); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("serialize encrypted project private key: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish encrypted project private key: %w", err)
	}
	return output.Bytes(), nil
}

// UnlockProjectPrivateKey decrypts the stored project private key.
func UnlockProjectPrivateKey(installationSecret, encryptedKey []byte) ([]byte, error) {
	if len(installationSecret) != 32 {
		return nil, fmt.Errorf("installation secret must contain 32 bytes")
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(encryptedKey))
	if err != nil || len(entities) != 1 {
		return nil, fmt.Errorf("invalid encrypted project private key")
	}
	if err := entities[0].DecryptPrivateKeys(deriveProjectPGPPassphrase(installationSecret)); err != nil {
		return nil, fmt.Errorf("decrypt project private key: %w", err)
	}
	var output bytes.Buffer
	writer, err := armor.Encode(&output, openpgp.PrivateKeyType, nil)
	if err != nil {
		return nil, fmt.Errorf("armor project private key: %w", err)
	}
	if err := entities[0].SerializePrivateWithoutSigning(writer, nil); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("serialize project private key: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish project private key: %w", err)
	}
	return output.Bytes(), nil
}

// ProjectKeyFingerprint returns the uppercase v4 OpenPGP fingerprint.
func ProjectKeyFingerprint(entity *openpgp.Entity) string {
	return fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint)
}

// VerifyProjectKeyPair decrypts an archived private key and compares its fingerprint with the public key.
func VerifyProjectKeyPair(installationSecret, encryptedPrivateKey, armoredPublicKey []byte) (string, error) {
	privateKey, err := UnlockProjectPrivateKey(installationSecret, encryptedPrivateKey)
	if err != nil {
		return "", fmt.Errorf("decrypt project private key: %w", err)
	}
	privateEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(privateKey))
	if err != nil || len(privateEntities) != 1 || privateEntities[0].PrivateKey == nil {
		return "", fmt.Errorf("invalid armored project private key")
	}
	publicEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armoredPublicKey))
	if err != nil || len(publicEntities) != 1 || publicEntities[0].PrivateKey != nil {
		return "", fmt.Errorf("invalid armored project public key")
	}
	privateFingerprint := ProjectKeyFingerprint(privateEntities[0])
	if privateFingerprint != ProjectKeyFingerprint(publicEntities[0]) {
		return "", fmt.Errorf("project PGP private and public key fingerprints do not match")
	}
	return privateFingerprint, nil
}

// DecryptProjectMessage decrypts one armored report message using the stored project key.
func DecryptProjectMessage(installationSecret, encryptedPrivateKey, encryptedMessage []byte) ([]byte, error) {
	privateKey, err := UnlockProjectPrivateKey(installationSecret, encryptedPrivateKey)
	if err != nil {
		return nil, err
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(privateKey))
	if err != nil || len(entities) != 1 {
		return nil, fmt.Errorf("invalid project private key")
	}
	block, err := armor.Decode(bytes.NewReader(encryptedMessage))
	if err != nil || block.Type != "PGP MESSAGE" {
		return nil, fmt.Errorf("invalid armored project OpenPGP message")
	}
	message, err := openpgp.ReadMessage(block.Body, entities, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt project OpenPGP message: %w", err)
	}
	plaintext, err := io.ReadAll(message.UnverifiedBody)
	if err != nil {
		return nil, fmt.Errorf("read decrypted project OpenPGP message: %w", err)
	}
	return plaintext, nil
}

// SignProjectPublicKey creates an armored detached signature over new public-key bytes.
func SignProjectPublicKey(installationSecret, encryptedPrivateKey, publicKey []byte) ([]byte, error) {
	privateKey, err := UnlockProjectPrivateKey(installationSecret, encryptedPrivateKey)
	if err != nil {
		return nil, err
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(privateKey))
	if err != nil || len(entities) != 1 {
		return nil, fmt.Errorf("invalid project private key")
	}
	var signature bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&signature, entities[0], bytes.NewReader(publicKey), nil); err != nil {
		return nil, fmt.Errorf("sign project public key: %w", err)
	}
	return signature.Bytes(), nil
}

func deriveProjectPGPPassphrase(installationSecret []byte) []byte {
	mac := hmac.New(sha256.New, installationSecret)
	_, _ = mac.Write([]byte("zipcodes:security:pgp-private-key:v1"))
	return mac.Sum(nil)
}
