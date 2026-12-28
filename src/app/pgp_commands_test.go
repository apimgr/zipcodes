package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
)

func TestKeyserverHostValidationAndRetrySchedule(t *testing.T) {
	for _, host := range []string{"keys.openpgp.org", "keyserver.ubuntu.com"} {
		if !validKeyserverHost(host) {
			t.Errorf("valid keyserver host %q was rejected", host)
		}
	}
	for _, host := range []string{"", "https://keys.openpgp.org", "127.0.0.1:443", "keys.example.test/path", "user@keys.example.test"} {
		if validKeyserverHost(host) {
			t.Errorf("invalid keyserver host %q was accepted", host)
		}
	}
	for attempt, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 8: 128 * time.Minute, 10: 6 * time.Hour} {
		if got := keyserverRetryDelay(attempt); got != want {
			t.Errorf("retry delay for attempt %d = %s, want %s", attempt, got, want)
		}
	}
}

func TestKeyserverResponseValidationAndRetryClassification(t *testing.T) {
	validResponse := httptest.NewRecorder()
	validResponse.Body.WriteString(`{"key_fpr":"0123456789ABCDEF","status":"published"}`)
	if err := validateKeyserverResponse("keys.openpgp.org", validResponse.Result()); err != nil {
		t.Fatalf("valid OpenPGP keyserver response: %v", err)
	}
	invalidResponse := httptest.NewRecorder()
	invalidResponse.Body.WriteString(`{"status":"published"}`)
	if err := validateKeyserverResponse("keys.openpgp.org", invalidResponse.Result()); err == nil {
		t.Fatal("keyserver success without a fingerprint was accepted")
	}
	if err := validateKeyserverResponse("keyserver.ubuntu.com", httptest.NewRecorder().Result()); err != nil {
		t.Fatalf("generic keyserver HTTP 200 response: %v", err)
	}
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		err := validateKeyserverResponse("keyserver.ubuntu.com", &http.Response{StatusCode: status})
		if err == nil || !retryableKeyserverError(err) {
			t.Errorf("HTTP %d error = %v, retryable=%v", status, err, retryableKeyserverError(err))
		}
	}
	permanent := validateKeyserverResponse("keyserver.ubuntu.com", &http.Response{StatusCode: http.StatusBadRequest})
	if permanent == nil || retryableKeyserverError(permanent) {
		t.Errorf("HTTP 400 error = %v, retryable=%v", permanent, retryableKeyserverError(permanent))
	}
	if got := (&keyserverHTTPError{status: http.StatusConflict}).Error(); got != "keyserver returned HTTP 409" {
		t.Errorf("keyserver error message = %q", got)
	}
	if !retryableKeyserverError(errors.New("temporary network failure")) {
		t.Fatal("non-HTTP keyserver error was not retried")
	}
}

func TestPGPPrivateExportRateLimitIsPerOperator(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	first := pgpExportRateLimitKey("uid:1001")
	second := pgpExportRateLimitKey("uid:1002")
	if err := db.SetAppSecret(first, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := checkPGPExportRateLimit(db, first); err == nil {
		t.Fatal("recent private-key export for the same operator was not limited")
	}
	if err := checkPGPExportRateLimit(db, second); err != nil {
		t.Fatalf("recent export by another operator was incorrectly limited: %v", err)
	}
}

func TestPGPImportRequiresTypedConfirmation(t *testing.T) {
	for _, test := range []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "exact confirmation", input: "IMPORT KEY\n"},
		{name: "wrong phrase", input: "import key\n", wantErr: true},
		{name: "empty phrase", input: "\n", wantErr: true},
		{name: "missing newline", input: "IMPORT KEY", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := confirmPGPImport(strings.NewReader(test.input))
			if (err != nil) != test.wantErr {
				t.Fatalf("confirmPGPImport() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestPGPExportConfirmationAndReason(t *testing.T) {
	for _, test := range []struct {
		input   string
		wantErr bool
	}{
		{input: "EXPORT PRIVATE KEY\n"},
		{input: "export private key\n", wantErr: true},
		{input: "DELETE KEY\n", wantErr: true},
	} {
		if err := confirmPGPExportPhrase(strings.NewReader(test.input)); (err != nil) != test.wantErr {
			t.Errorf("confirmPGPExportPhrase(%q) = %v, wantErr %v", test.input, err, test.wantErr)
		}
	}
	if reason, err := readPGPExportReason(strings.NewReader("scheduled key migration\n")); err != nil || reason != "scheduled key migration" {
		t.Fatalf("readPGPExportReason() = %q, %v", reason, err)
	}
	for _, input := range []string{"\n", strings.Repeat("x", 1025) + "\n", "no newline"} {
		if _, err := readPGPExportReason(strings.NewReader(input)); err == nil {
			t.Errorf("readPGPExportReason accepted %q", input)
		}
	}
	if err := confirmPGPExportPhrase(strings.NewReader("no\n"), "es"); err == nil || err.Error() != "Se canceló la exportación de la clave privada." {
		t.Errorf("Spanish export cancellation = %v", err)
	}
	if _, err := readPGPExportReason(strings.NewReader("\n"), "es"); err == nil || err.Error() != "El motivo debe tener entre 1 y 1024 caracteres." {
		t.Errorf("Spanish invalid export reason = %v", err)
	}
}

func TestProjectPGPRotationReencryptsReportsAndSignsNewKey(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPublic, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	oldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	oldEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(oldPublic))
	if err != nil || len(oldEntities) != 1 {
		t.Fatalf("read original public key: %v", err)
	}
	report := []byte("rotation must preserve the private report body")
	oldCiphertext, err := projectsecurity.EncryptArmoredToPublicKey(oldPublic, report)
	if err != nil {
		t.Fatal(err)
	}
	insertPGPReport(t, db, oldCiphertext)
	if err := rotateProjectPGPKey(context.Background(), cfg, securityDir, db, secret); err != nil {
		t.Fatal(err)
	}
	newPublic, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	newPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(oldPublic, newPublic) {
		t.Fatal("rotation kept the previous public key")
	}
	if _, err := os.Stat(filepath.Join(securityDir, "pgp.priv.old.asc.enc")); err != nil {
		t.Fatalf("retired private key was not retained: %v", err)
	}
	newEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(newPublic))
	if err != nil || len(newEntities) != 1 {
		t.Fatalf("read rotated public key: %v", err)
	}
	signature, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc.sig"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(oldEntities, bytes.NewReader(newPublic), bytes.NewReader(signature), nil); err != nil {
		t.Fatalf("new public key signature did not verify with previous key: %v", err)
	}
	rotatedBody, found, err := db.FirstPGPSecurityReportBody(context.Background())
	if err != nil || !found {
		t.Fatalf("rotated report body found=%v error=%v", found, err)
	}
	plaintext, err := projectsecurity.DecryptProjectMessage(secret, newPrivate, rotatedBody)
	if err != nil || !bytes.Equal(plaintext, report) {
		t.Fatalf("rotated report plaintext=%q error=%v", plaintext, err)
	}
	if _, err := projectsecurity.DecryptProjectMessage(secret, oldPrivate, rotatedBody); err == nil {
		t.Fatal("rotated report remained encrypted to the previous key")
	}
	metadata, found := mustLoadPGPMetadata(t, db)
	if !found || metadata.Fingerprint != projectsecurity.ProjectKeyFingerprint(newEntities[0]) || metadata.LastRotatedAt == nil {
		t.Fatalf("rotated key metadata = %#v", metadata)
	}
}

func TestProjectPGPRotationInsideRetentionReplacesRetiredKey(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	retiredPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	if err := rotateProjectPGPKey(context.Background(), cfg, securityDir, db, secret); err != nil {
		t.Fatal(err)
	}
	secondOldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotateProjectPGPKey(context.Background(), cfg, securityDir, db, secret); err != nil {
		t.Fatalf("second rotation inside the retention period: %v", err)
	}
	retiredPrivate, err := os.ReadFile(retiredPath)
	if err != nil || !bytes.Equal(retiredPrivate, secondOldPrivate) {
		t.Fatalf("retired key = current key before second rotation, error=%v", err)
	}
}

func TestProjectPGPRotationRecoveryRollsBackWithoutReports(t *testing.T) {
	for _, state := range []string{"partial", "complete"} {
		t.Run(state, func(t *testing.T) {
			db, securityDir, cfg, secret := newPGPCommandTestState(t)
			if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(securityDir, "pgp.pub.asc")
			privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
			oldPublic, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			oldPrivate, err := os.ReadFile(privatePath)
			if err != nil {
				t.Fatal(err)
			}
			_, nextPrivate, nextPublic, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			encryptedNextPrivate, err := projectsecurity.ProtectProjectPrivateKey(secret, nextPrivate)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.pub"), oldPublic); err != nil {
				t.Fatal(err)
			}
			if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.private"), oldPrivate); err != nil {
				t.Fatal(err)
			}
			if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.signature.absent"), []byte("absent\n")); err != nil {
				t.Fatal(err)
			}
			switch state {
			case "partial":
				if err := os.Remove(privatePath); err != nil {
					t.Fatal(err)
				}
				if err := writePrivateModeFile(filepath.Join(securityDir, "pgp.priv.asc.enc.old"), oldPrivate); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(securityDir, "pgp.priv.asc.enc.old"), filepath.Join(securityDir, "pgp.priv.old.asc.enc")); err != nil {
					t.Fatal(err)
				}
				if err := writePrivateModeFile(filepath.Join(securityDir, "pgp.pub.asc.new"), nextPublic); err != nil {
					t.Fatal(err)
				}
				if err := writePrivateModeFile(filepath.Join(securityDir, "pgp.priv.asc.enc.new"), encryptedNextPrivate); err != nil {
					t.Fatal(err)
				}
			case "complete":
				if err := writePrivateModeFile(publicPath, nextPublic); err != nil {
					t.Fatal(err)
				}
				if err := writePrivateModeFile(privatePath, encryptedNextPrivate); err != nil {
					t.Fatal(err)
				}
			}
			if err := recoverProjectPGPRotation(context.Background(), cfg, securityDir, db, secret); err != nil {
				t.Fatal(err)
			}
			restoredPublic, err := os.ReadFile(publicPath)
			if err != nil || !bytes.Equal(restoredPublic, oldPublic) {
				t.Fatalf("restored public key differs from active key: %v", err)
			}
			restoredPrivate, err := os.ReadFile(privatePath)
			if err != nil || !bytes.Equal(restoredPrivate, oldPrivate) {
				t.Fatalf("restored private key differs from active key: %v", err)
			}
			for _, path := range []string{"pgp.pub.asc.new", "pgp.priv.asc.enc.new", ".pgp.rollback.pub", ".pgp.rollback.private", "pgp.priv.old.asc.enc"} {
				if _, err := os.Stat(filepath.Join(securityDir, path)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("recovery left %s behind: %v", path, err)
				}
			}
		})
	}
}

func TestProjectPGPRotationRecoveryRejectsMalformedStagedPublicKey(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPublic, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	oldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	stagedPublicPath := publicPath + ".new"
	if err := writePrivateModeFile(stagedPublicPath, []byte("not an OpenPGP public key\n")); err != nil {
		t.Fatal(err)
	}
	if err := recoverProjectPGPRotation(context.Background(), cfg, securityDir, db, secret); err == nil {
		t.Fatal("malformed staged public key was accepted")
	}
	for path, want := range map[string][]byte{publicPath: oldPublic, privatePath: oldPrivate, stagedPublicPath: []byte("not an OpenPGP public key\n")} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("recovery changed %s: err=%v", filepath.Base(path), err)
		}
	}
}

func TestProjectPGPRotationRecoveryUsesDatabaseMarkerWithoutReports(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPublic, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	oldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	entity, nextPrivate, nextPublic, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedNextPrivate, err := projectsecurity.ProtectProjectPrivateKey(secret, nextPrivate)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := projectsecurity.SignProjectPublicKey(secret, oldPrivate, nextPublic)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.pub"), oldPublic); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.private"), oldPrivate); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateModeFile(filepath.Join(securityDir, ".pgp.rollback.signature.absent"), []byte("absent\n")); err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now().UTC()
	metadata := projectPGPMetadata{Fingerprint: projectsecurity.ProjectKeyFingerprint(entity), CreatedAt: rotatedAt, ExpiresAt: rotatedAt.Add(2 * 365 * 24 * time.Hour), LastRotatedAt: &rotatedAt, KeyserversPublished: map[string]string{}}
	if err := db.ReencryptPGPSecurityReports(context.Background(), func(body []byte) ([]byte, error) { return body, nil }, metadata); err != nil {
		t.Fatalf("commit rotation metadata with no report bodies: %v", err)
	}
	for path, value := range map[string][]byte{
		publicPath + ".new":  nextPublic,
		privatePath + ".new": encryptedNextPrivate,
		filepath.Join(securityDir, "pgp.pub.asc.sig.new"): signature,
	} {
		if err := writePrivateModeFile(path, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(privatePath, filepath.Join(securityDir, "pgp.priv.old.asc.enc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(publicPath+".new", publicPath); err != nil {
		t.Fatal(err)
	}
	if err := recoverProjectPGPRotation(context.Background(), cfg, securityDir, db, secret); err != nil {
		t.Fatalf("recover committed partial file installation: %v", err)
	}
	activePublic, err := os.ReadFile(publicPath)
	if err != nil || !bytes.Equal(activePublic, nextPublic) {
		t.Fatalf("active public key does not match committed rotation: %v", err)
	}
	activePrivate, err := os.ReadFile(privatePath)
	if err != nil || !bytes.Equal(activePrivate, encryptedNextPrivate) {
		t.Fatalf("active private key does not match committed rotation: %v", err)
	}
	retiredPrivate, err := os.ReadFile(filepath.Join(securityDir, "pgp.priv.old.asc.enc"))
	if err != nil || !bytes.Equal(retiredPrivate, oldPrivate) {
		t.Fatalf("retired private key was not preserved: %v", err)
	}
	stored, found := mustLoadPGPMetadata(t, db)
	if !found || stored.Fingerprint != metadata.Fingerprint {
		t.Fatalf("committed fingerprint = %q, found=%v", stored.Fingerprint, found)
	}
}

func TestProjectPGPRotationRecoveryReplacesExistingRetiredKey(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(securityDir, "pgp.pub.asc")
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	oldPrivate, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	entity, nextPrivate, nextPublic, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedNextPrivate, err := projectsecurity.ProtectProjectPrivateKey(secret, nextPrivate)
	if err != nil {
		t.Fatal(err)
	}
	retiredPath := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	if err := writePrivateModeFile(retiredPath, []byte("previously retired key")); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string][]byte{
		publicPath + ".new":  nextPublic,
		privatePath + ".new": encryptedNextPrivate,
	} {
		if err := writePrivateModeFile(path, value); err != nil {
			t.Fatal(err)
		}
	}
	rotatedAt := time.Now().UTC()
	metadata := projectPGPMetadata{
		Fingerprint:         projectsecurity.ProjectKeyFingerprint(entity),
		CreatedAt:           rotatedAt,
		ExpiresAt:           rotatedAt.Add(2 * 365 * 24 * time.Hour),
		LastRotatedAt:       &rotatedAt,
		KeyserversPublished: map[string]string{},
	}
	if err := db.ReencryptPGPSecurityReports(context.Background(), func(body []byte) ([]byte, error) { return body, nil }, metadata); err != nil {
		t.Fatalf("commit rotation metadata without reports: %v", err)
	}
	if err := recoverProjectPGPRotation(context.Background(), cfg, securityDir, db, secret); err != nil {
		t.Fatalf("recover committed rotation with prior retired key: %v", err)
	}
	retiredPrivate, err := os.ReadFile(retiredPath)
	if err != nil || !bytes.Equal(retiredPrivate, oldPrivate) {
		t.Fatalf("retired key after recovery does not match the key being rotated: %v", err)
	}
	activePrivate, err := os.ReadFile(privatePath)
	if err != nil || !bytes.Equal(activePrivate, encryptedNextPrivate) {
		t.Fatalf("active private key after recovery does not match committed key: %v", err)
	}
	info, err := os.Stat(retiredPath)
	if err != nil {
		t.Fatalf("inspect retired key timestamp: %v", err)
	}
	if delta := info.ModTime().Sub(rotatedAt); delta > time.Second || delta < -time.Second {
		t.Fatalf("retired key timestamp=%v, want approximately %v", info.ModTime(), rotatedAt)
	}
}

func newPGPCommandTestState(t *testing.T) (*database.DB, string, *config.ServerConfig, []byte) {
	t.Helper()
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	securityDir := filepath.Join(t.TempDir(), "security")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "example.test"
	cfg.Web.Security.Keyservers = []string{}
	return db, securityDir, cfg, secrets["installation_secret"]
}

func mustLoadPGPMetadata(t *testing.T, db *database.DB) (projectPGPMetadata, bool) {
	t.Helper()
	metadata, found, err := loadPGPMetadata(db)
	if err != nil {
		t.Fatalf("load project PGP metadata: %v", err)
	}
	return metadata, found
}

func TestLoadPGPMetadataMigratesLegacyAppSecret(t *testing.T) {
	db, _, _, _ := newPGPCommandTestState(t)
	createdAt := time.Now().UTC().Truncate(time.Second)
	want := projectPGPMetadata{Fingerprint: strings.Repeat("A", 40), CreatedAt: createdAt, ExpiresAt: createdAt.Add(2 * 365 * 24 * time.Hour), KeyserversPublished: map[string]string{"keys.example": "2026-12-20T00:00:00Z"}}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	legacyValue := base64.StdEncoding.EncodeToString(encoded)
	if err := db.SetAppSecret("pgp.metadata", legacyValue); err != nil {
		t.Fatal(err)
	}
	got, found, err := loadPGPMetadata(db)
	if err != nil || !found || got.Fingerprint != want.Fingerprint || got.CreatedAt != want.CreatedAt || got.KeyserversPublished["keys.example"] != want.KeyserversPublished["keys.example"] {
		t.Fatalf("migrated PGP metadata = %#v, found=%v, err=%v", got, found, err)
	}
	if _, found, err := db.GetAppSecret("pgp.metadata"); err != nil || found {
		t.Fatalf("legacy PGP app secret remains: found=%v err=%v", found, err)
	}
	stored, storedFound, err := db.GetPGPKeyMetadata(context.Background())
	if err != nil || !storedFound || stored.Fingerprint != want.Fingerprint {
		t.Fatalf("migrated metadata row = %#v found=%v err=%v", stored, storedFound, err)
	}
}

func TestLoadPGPMetadataPropagatesDatabaseAndMalformedRowErrors(t *testing.T) {
	t.Run("malformed table metadata", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "malformed.db")
		db, err := database.Initialize(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		rawDB, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(context.Background(), `INSERT INTO security_pgp_key_metadata(id,fingerprint,created_at,expires_at,keyservers_published) VALUES(1,?,?,?,?)`, strings.Repeat("A", 40), time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Add(24*time.Hour).Format(time.RFC3339Nano), "not-json"); err != nil {
			t.Fatal(err)
		}
		if err := rawDB.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = database.Initialize(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, _, err := loadPGPMetadata(db); err == nil {
			t.Fatal("malformed PGP metadata was treated as missing")
		}
	})
	t.Run("database error", func(t *testing.T) {
		db, _, _, _ := newPGPCommandTestState(t)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadPGPMetadata(db); err == nil {
			t.Fatal("closed database error was treated as missing PGP metadata")
		}
	})
}

func TestProjectPGPIdentityUsesResolvedFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "resolved.example.test")
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "reference-only.example.test"
	cfg.Server.Branding.Title = "Example"
	if got := projectPGPIdentity(cfg); got != "Example Security <security@resolved.example.test>" {
		t.Fatalf("project PGP identity = %q", got)
	}
}

func TestPGPGenerateWritesRecoverableKeyAndMetadata(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	publicKey, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc"))
	if err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := os.ReadFile(filepath.Join(securityDir, "pgp.priv.asc.enc"))
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := projectsecurity.UnlockProjectPrivateKey(secret, encryptedPrivate)
	if err != nil {
		t.Fatalf("recover encrypted private key: %v", err)
	}
	publicEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil || len(publicEntities) != 1 {
		t.Fatalf("read generated public key: entities=%d error=%v", len(publicEntities), err)
	}
	privateEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(privateKey))
	if err != nil || len(privateEntities) != 1 {
		t.Fatalf("read recovered private key: entities=%d error=%v", len(privateEntities), err)
	}
	wantFingerprint := projectsecurity.ProjectKeyFingerprint(publicEntities[0])
	metadata, found := mustLoadPGPMetadata(t, db)
	if !found || metadata.Fingerprint != wantFingerprint || metadata.Revoked {
		t.Fatalf("generated key metadata = %#v, found=%v", metadata, found)
	}
	if projectsecurity.ProjectKeyFingerprint(privateEntities[0]) != wantFingerprint {
		t.Fatal("encrypted private key did not recover the generated public key's identity")
	}
	if len(wantFingerprint) != 40 || metadata.ExpiresAt.Sub(metadata.CreatedAt) < 2*365*24*time.Hour-time.Minute {
		t.Fatalf("generated fingerprint/expiry = %q / %s", wantFingerprint, metadata.ExpiresAt.Sub(metadata.CreatedAt))
	}
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err == nil {
		t.Fatal("second generate replaced an existing keypair")
	}
}

func TestPGPImportRequiresTypedConfirmationAndAllowsIdentityOverride(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	sourceCfg := config.DefaultConfig()
	sourceCfg.Server.FQDN = "different.example.test"
	sourceDB, sourceDir, _, sourceSecret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, sourceDir, sourceDB, sourceSecret, sourceCfg); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := sourceDB.Close(); err != nil {
			t.Errorf("close source PGP test database: %v", err)
		}
	}()
	importedInput, err := projectsecurity.UnlockProjectPrivateKey(sourceSecret, mustReadFile(t, filepath.Join(sourceDir, "pgp.priv.asc.enc")))
	if err != nil {
		t.Fatal(err)
	}
	inputPath := filepath.Join(t.TempDir(), "backup-private.asc")
	if err := os.WriteFile(inputPath, importedInput, 0o600); err != nil {
		t.Fatal(err)
	}
	setPGPStdin(t, "IMPORT KEY\nIMPORT MISMATCH\n")
	if err := runPGPAction([]string{"import", inputPath}, securityDir, db, secret, cfg); err != nil {
		t.Fatalf("import with typed mismatch override: %v", err)
	}
	publicKey := mustReadFile(t, filepath.Join(securityDir, "pgp.pub.asc"))
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil || len(entities) != 1 {
		t.Fatalf("read imported public key: entities=%d error=%v", len(entities), err)
	}
	metadata, found := mustLoadPGPMetadata(t, db)
	if !found || metadata.Fingerprint != projectsecurity.ProjectKeyFingerprint(entities[0]) {
		t.Fatalf("import metadata = %#v, found=%v", metadata, found)
	}
	storedPrivate := mustReadFile(t, filepath.Join(securityDir, "pgp.priv.asc.enc"))
	recovered, err := projectsecurity.UnlockProjectPrivateKey(secret, storedPrivate)
	if err != nil {
		t.Fatalf("recover imported private key: %v", err)
	}
	recoveredEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(recovered))
	if err != nil || len(recoveredEntities) != 1 || projectsecurity.ProjectKeyFingerprint(recoveredEntities[0]) != metadata.Fingerprint {
		t.Fatalf("recovered imported private key fingerprint mismatch: entities=%d error=%v", len(recoveredEntities), err)
	}

	// A missing exact first confirmation must leave the import destination empty.
	secondDB, secondDir, secondCfg, secondSecret := newPGPCommandTestState(t)
	setPGPStdin(t, "import key\n")
	if err := runPGPAction([]string{"import", inputPath}, secondDir, secondDB, secondSecret, secondCfg); err == nil {
		t.Fatal("import accepted a nonmatching typed confirmation")
	}
	if _, err := os.Stat(filepath.Join(secondDir, "pgp.pub.asc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled import left a public key behind: %v", err)
	}
}

func TestPGPDeleteRemovesKeyMaterialAndRevokesMetadata(t *testing.T) {
	db, securityDir, cfg, secret := newPGPCommandTestState(t)
	if err := runPGPAction([]string{"generate"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	metadataBefore, found := mustLoadPGPMetadata(t, db)
	if !found {
		t.Fatal("generated metadata missing before deletion")
	}
	for _, name := range []string{"pgp.priv.old.asc.enc", "pgp.pub.asc.sig"} {
		if err := os.WriteFile(filepath.Join(securityDir, name), []byte("retired material"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if _, err := config.LoadFile(configPath); err != nil {
		t.Fatalf("load temporary config: %v", err)
	}
	setPGPStdin(t, "DELETE KEY\n")
	if err := runPGPAction([]string{"delete"}, securityDir, db, secret, cfg); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pgp.priv.asc.enc", "pgp.pub.asc", "pgp.priv.old.asc.enc", "pgp.pub.asc.sig"} {
		if _, err := os.Stat(filepath.Join(securityDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("deleted key material %s remains: %v", name, err)
		}
	}
	metadataAfter, found := mustLoadPGPMetadata(t, db)
	if !found || !metadataAfter.Revoked || metadataAfter.Fingerprint != metadataBefore.Fingerprint {
		t.Fatalf("deleted key metadata = %#v, found=%v", metadataAfter, found)
	}
	persisted, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(persisted), "publish_pgp_key: false") {
		t.Fatalf("publication setting after deletion = %q, error=%v", persisted, err)
	}
}

func setPGPStdin(t *testing.T, value string) {
	t.Helper()
	previous := os.Stdin
	input, err := os.CreateTemp(t.TempDir(), "stdin-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := input.WriteString(value); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	t.Cleanup(func() {
		os.Stdin = previous
		_ = input.Close()
	})
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func insertPGPReport(t *testing.T, db *database.DB, ciphertext []byte) {
	t.Helper()
	hash := sha256.Sum256([]byte("status-token"))
	if err := db.CreateSecurityReport(context.Background(), database.SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "API", Status: "received",
		BodyEncrypted: ciphertext, BodyAlgorithm: "pgp", ContactEncrypted: []byte("encrypted-contact"),
		CreditPreference: "no", TokenHash: hex.EncodeToString(hash[:]),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestKeyserverRequestFormats(t *testing.T) {
	publicKey := []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nabc\n-----END PGP PUBLIC KEY BLOCK-----\n")
	tests := []struct {
		host        string
		contentType string
		contains    string
	}{
		{"keys.openpgp.org", "application/json", `"keytext":"-----BEGIN PGP PUBLIC KEY BLOCK-----`},
		{"keyserver.ubuntu.com", "application/x-www-form-urlencoded", "keytext="},
	}
	for _, test := range tests {
		request, err := keyserverRequest(context.Background(), test.host, publicKey)
		if err != nil {
			t.Fatalf("keyserverRequest(%q): %v", test.host, err)
		}
		if request.Method != "POST" || request.Header.Get("Content-Type") != test.contentType {
			t.Errorf("request for %q: method=%q content-type=%q", test.host, request.Method, request.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil || !strings.Contains(string(body), test.contains) {
			t.Errorf("request body for %q = %q, error %v", test.host, body, err)
		}
	}
}

func TestPGPMaintenanceLoadsStateBeforeRejectingUnknownAction(t *testing.T) {
	if !isElevatedAtStart() {
		t.Skip("PGP maintenance command requires an elevated test process")
	}
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  database:\n    driver: sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: adm_test-only-00000000000000000000000000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DIR", root)

	err := handlePGPMaintenance([]string{"unknown"}, configDir, dataDir, "es")
	if err == nil || !strings.Contains(err.Error(), "Acción PGP desconocida") {
		t.Fatalf("unknown PGP action error = %v", err)
	}
}
