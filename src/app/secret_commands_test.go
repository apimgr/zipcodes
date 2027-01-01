package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
)

func TestRuntimeCSRFSecretFailureRejectsPreviouslyValidToken(t *testing.T) {
	for _, test := range []struct {
		name          string
		value         string
		previousState bool
		previousUntil string
	}{
		{name: "missing secret"},
		{name: "malformed secret", value: "invalid"},
		{name: "previous secret without expiry", previousState: true},
		{name: "previous secret with malformed expiry", previousState: true, previousUntil: "invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if test.previousState {
				if _, err := db.InitializeProjectSecrets(); err != nil {
					t.Fatal(err)
				}
				previous := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))
				if err := db.SetAppSecret("csrf_token_secret_previous", previous); err != nil {
					t.Fatal(err)
				}
				if test.previousUntil != "" {
					if err := db.SetAppSecret("csrf_token_secret_previous_until", test.previousUntil); err != nil {
						t.Fatal(err)
					}
				}
			}
			if test.value != "" {
				if err := db.SetAppSecret("csrf_token_secret", test.value); err != nil {
					t.Fatal(err)
				}
			}
			key := []byte(strings.Repeat("k", 32))
			server.ConfigureCSRFSecrets(key, nil, time.Time{})
			t.Cleanup(func() { server.ConfigureCSRFSecrets([]byte(strings.Repeat("r", 32)), nil, time.Time{}) })
			nonce := []byte("0123456789abcdef0123456789abcdef")
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write([]byte("csrf-v1\x00"))
			var size [4]byte
			binary.BigEndian.PutUint32(size[:], 0)
			_, _ = mac.Write(size[:])
			binary.BigEndian.PutUint32(size[:], uint32(len(nonce)))
			_, _ = mac.Write(size[:])
			_, _ = mac.Write(nonce)
			token := base64.RawURLEncoding.EncodeToString(append(append([]byte(nil), nonce...), mac.Sum(nil)...))

			if err := refreshRuntimeCSRFSecretKeys(db, time.Now().UTC()); err == nil {
				t.Fatal("runtime CSRF refresh succeeded without a valid persisted secret")
			}

			app := server.New(db, config.DefaultConfig(), "127.0.0.1", "8000", "test", "", "test", nil)
			form := url.Values{"csrf_token": {token}}
			request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
			response := httptest.NewRecorder()
			app.Router().ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("previously valid CSRF token returned status %d, want %d", response.Code, http.StatusForbidden)
			}
		})
	}
}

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

func TestAutomaticCSRFSecretRotationRejectsIncompletePreviousState(t *testing.T) {
	for _, test := range []struct {
		name          string
		previousKey   bool
		previousUntil bool
	}{
		{name: "previous key without expiry", previousKey: true},
		{name: "expiry without previous key", previousUntil: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			initial, err := db.InitializeProjectSecrets()
			if err != nil {
				t.Fatal(err)
			}
			previous := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))
			if test.previousKey {
				if err := db.SetAppSecret("csrf_token_secret_previous", previous); err != nil {
					t.Fatal(err)
				}
			}
			if test.previousUntil {
				until := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
				if err := db.SetAppSecret("csrf_token_secret_previous_until", until); err != nil {
					t.Fatal(err)
				}
			}

			if err := rotateDueHMACSecrets(context.Background(), db, time.Now().UTC(), true); err == nil {
				t.Fatal("rotation succeeded with incomplete previous-secret state")
			}
			current, found, err := db.GetAppSecret("csrf_token_secret")
			if err != nil || !found || current != base64.StdEncoding.EncodeToString(initial["csrf_token_secret"]) {
				t.Fatalf("current CSRF secret changed after refused rotation: found=%t err=%v", found, err)
			}
			storedPrevious, found, err := db.GetAppSecret("csrf_token_secret_previous")
			if err != nil || found != test.previousKey || test.previousKey && storedPrevious != previous {
				t.Fatalf("previous CSRF secret changed after refused rotation: found=%t err=%v", found, err)
			}
		})
	}
}

func TestCookieSigningKeyRotationRejectsIncompletePreviousState(t *testing.T) {
	for _, test := range []struct {
		name          string
		previousKey   bool
		previousUntil bool
	}{
		{name: "previous key without expiry", previousKey: true},
		{name: "expiry without previous key", previousUntil: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			initial, err := db.InitializeProjectSecrets()
			if err != nil {
				t.Fatal(err)
			}
			if test.previousKey {
				if err := db.SetAppSecret("cookie_signing_key_previous", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))); err != nil {
					t.Fatal(err)
				}
			}
			if test.previousUntil {
				until := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
				if err := db.SetAppSecret("cookie_signing_key_previous_until", until); err != nil {
					t.Fatal(err)
				}
			}

			if err := rotateDueCookieSigningKey(context.Background(), db, time.Now().UTC().Add(91*24*time.Hour)); err == nil {
				t.Fatal("rotation succeeded with incomplete previous-secret state")
			}
			current, found, err := db.GetAppSecret("cookie_signing_key")
			if err != nil || !found || current != base64.StdEncoding.EncodeToString(initial["cookie_signing_key"]) {
				t.Fatalf("current cookie signing key changed after refused rotation: found=%t err=%v", found, err)
			}
		})
	}
}

func TestHMACPreviousSecretCleanupRejectsIncompleteState(t *testing.T) {
	for _, test := range []struct {
		name          string
		previousKey   bool
		previousUntil bool
	}{
		{name: "previous key without expiry", previousKey: true},
		{name: "expiry without previous key", previousUntil: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.InitializeProjectSecrets(); err != nil {
				t.Fatal(err)
			}
			if test.previousKey {
				if err := db.SetAppSecret("cookie_signing_key_previous", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))); err != nil {
					t.Fatal(err)
				}
			}
			if test.previousUntil {
				until := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
				if err := db.SetAppSecret("cookie_signing_key_previous_until", until); err != nil {
					t.Fatal(err)
				}
			}

			if err := cleanupExpiredHMACPreviousSecrets(context.Background(), db, time.Now().UTC().Add(8*24*time.Hour)); err == nil {
				t.Fatal("cleanup accepted incomplete previous-secret state")
			}
		})
	}
}

func TestAutomaticCSRFSecretRotationPreservesKeysWhenExpiryCleanupFails(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "server.db")
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	previous := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))
	if err := db.SetAppSecret("csrf_token_secret_previous", previous); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if err := db.SetAppSecret("csrf_token_secret_previous_until", expired); err != nil {
		t.Fatal(err)
	}
	triggerDB, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := triggerDB.Exec(`CREATE TRIGGER fail_csrf_previous_cleanup BEFORE DELETE ON app_secrets WHEN OLD.name='csrf_token_secret_previous' BEGIN SELECT RAISE(ABORT, 'injected expiry cleanup failure'); END`); err != nil {
		_ = triggerDB.Close()
		t.Fatal(err)
	}
	if err := triggerDB.Close(); err != nil {
		t.Fatal(err)
	}

	if err := rotateDueHMACSecrets(context.Background(), db, time.Now().UTC(), true); err == nil {
		t.Fatal("rotation succeeded after previous-key cleanup failed")
	}
	current, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil || !found || current != base64.StdEncoding.EncodeToString(initial["csrf_token_secret"]) {
		t.Fatalf("current CSRF secret changed after cleanup failure: found=%t err=%v", found, err)
	}
	storedPrevious, found, err := db.GetAppSecret("csrf_token_secret_previous")
	if err != nil || !found || storedPrevious != previous {
		t.Fatalf("previous CSRF secret changed after cleanup failure: found=%t err=%v", found, err)
	}
	storedExpiry, found, err := db.GetAppSecret("csrf_token_secret_previous_until")
	if err != nil || !found || storedExpiry != expired {
		t.Fatalf("previous CSRF expiry changed after cleanup failure: found=%t err=%v", found, err)
	}
}

func TestStartupHMACRotationDoesNotRotateCookieSigningKey(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	initialCookieKey := base64.StdEncoding.EncodeToString(initial["cookie_signing_key"])
	if err := rotateDueHMACSecrets(context.Background(), db, time.Now().UTC().Add(200*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	current, found, err := db.GetAppSecret("cookie_signing_key")
	if err != nil || !found || current != initialCookieKey {
		t.Fatalf("startup HMAC check changed cookie key: found=%t err=%v", found, err)
	}
}

func TestCookieSigningKeyRotationRecordsScheduledIntent(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if err := rotateDueCookieSigningKey(context.Background(), db, time.Now().UTC().Add(91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	current, found, err := db.GetAppSecret("cookie_signing_key")
	if err != nil || !found || current == base64.StdEncoding.EncodeToString(initial["cookie_signing_key"]) {
		t.Fatalf("cookie signing key did not rotate: found=%t err=%v", found, err)
	}
	previous, found, err := db.GetAppSecret("cookie_signing_key_previous")
	if err != nil || !found || previous != base64.StdEncoding.EncodeToString(initial["cookie_signing_key"]) {
		t.Fatalf("previous cookie signing key = %q, found=%t err=%v", previous, found, err)
	}
	audit, err := os.ReadFile(filepath.Join(testAuditLogDirectory, "audit.log"))
	if err != nil || !strings.Contains(string(audit), "security.cookie_signing_key_rotated") || !strings.Contains(string(audit), "scheduled 90-day rotation") || !strings.Contains(string(audit), `"recovered":false`) {
		t.Fatalf("scheduled cookie key audit intent missing: err=%v", err)
	}
}

func TestCookieSigningKeyRotationDefersWithoutChangingState(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	oldKey := base64.StdEncoding.EncodeToString(initial["cookie_signing_key"])
	newKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	if err := db.RotateAppSecret(context.Background(), "cookie_signing_key", oldKey, newKey, time.Now().UTC().Add(7*24*time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	updatedBefore, found, err := db.GetAppSecretUpdatedAt("cookie_signing_key")
	if err != nil || !found {
		t.Fatalf("read cookie key update time: found=%t err=%v", found, err)
	}
	if err := rotateDueCookieSigningKey(context.Background(), db, time.Now().UTC().Add(91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	current, found, err := db.GetAppSecret("cookie_signing_key")
	updatedAfter, updatedFound, updatedErr := db.GetAppSecretUpdatedAt("cookie_signing_key")
	if err != nil || !found || current != newKey || updatedErr != nil || !updatedFound || !updatedAfter.Equal(updatedBefore) {
		t.Fatalf("rotation changed state while previous key existed: valueChanged=%t before=%s after=%s err=%v/%v", current != newKey, updatedBefore, updatedAfter, err, updatedErr)
	}
}

func TestCookieSigningKeyRotationDefersInDegradedModeWithoutChangingState(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	initialKey := base64.StdEncoding.EncodeToString(initial["cookie_signing_key"])
	updatedBefore, found, err := db.GetAppSecretUpdatedAt("cookie_signing_key")
	if err != nil || !found {
		t.Fatalf("read cookie key update time: found=%t err=%v", found, err)
	}
	if err := rotateDueCookieSigningKeyWithDegradedState(context.Background(), db, time.Now().UTC().Add(91*24*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	current, found, err := db.GetAppSecret("cookie_signing_key")
	updatedAfter, updatedFound, updatedErr := db.GetAppSecretUpdatedAt("cookie_signing_key")
	if err != nil || !found || current != initialKey || updatedErr != nil || !updatedFound || !updatedAfter.Equal(updatedBefore) {
		t.Fatalf("degraded rotation changed state: found=%t before=%s after=%s err=%v/%v", found, updatedBefore, updatedAfter, err, updatedErr)
	}
}

func TestCookieSigningKeyRotationDueRejectsDegradedOrPreviousKey(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name           string
		keyFound       bool
		previousExists bool
		degraded       bool
		age            time.Duration
		want           bool
	}{
		{name: "due", keyFound: true, age: 91 * 24 * time.Hour, want: true},
		{name: "not old enough", keyFound: true, age: 89 * 24 * time.Hour},
		{name: "previous key exists", keyFound: true, previousExists: true, age: 91 * 24 * time.Hour},
		{name: "database degraded", keyFound: true, degraded: true, age: 91 * 24 * time.Hour},
		{name: "key missing", age: 91 * 24 * time.Hour},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := cookieSigningKeyRotationDue(now, now.Add(-test.age), test.keyFound, test.previousExists, test.degraded)
			if got != test.want {
				t.Fatalf("rotation due = %t, want %t", got, test.want)
			}
		})
	}
}

func TestCookieSigningKeyRotationReturnsDatabaseFailureWithoutMutation(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rotateDueCookieSigningKey(context.Background(), db, time.Now().UTC().Add(91*24*time.Hour)); err == nil {
		t.Fatal("closed database was treated as successful key rotation")
	}
}

func TestAutomaticSecretRotationRollsBackWhenAuditIntentCannotBeStored(t *testing.T) {
	for _, test := range []struct {
		name   string
		rotate func(context.Context, *database.DB, time.Time) error
		secret string
	}{
		{name: "csrf", rotate: func(ctx context.Context, db *database.DB, now time.Time) error {
			return rotateDueHMACSecrets(ctx, db, now, true)
		}, secret: "csrf_token_secret"},
		{name: "cookie signing", rotate: rotateDueCookieSigningKey, secret: "cookie_signing_key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			databasePath := filepath.Join(t.TempDir(), "server.db")
			db, err := database.Initialize(databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			initial, err := db.InitializeProjectSecrets()
			if err != nil {
				t.Fatal(err)
			}
			oldUpdatedAt := time.Now().UTC().Add(-200 * 24 * time.Hour).Format(time.RFC3339Nano)
			triggerDB, err := sql.Open("sqlite", databasePath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := triggerDB.Exec(`UPDATE app_secrets SET updated_at=? WHERE name=?`, oldUpdatedAt, test.secret); err != nil {
				_ = triggerDB.Close()
				t.Fatal(err)
			}
			if _, err := triggerDB.Exec(`CREATE TRIGGER fail_rotation_audit BEFORE INSERT ON audit_outbox BEGIN SELECT RAISE(ABORT, 'injected audit staging failure'); END`); err != nil {
				_ = triggerDB.Close()
				t.Fatal(err)
			}
			if err := triggerDB.Close(); err != nil {
				t.Fatal(err)
			}

			if err := test.rotate(context.Background(), db, time.Now().UTC()); err == nil {
				t.Fatal("rotation succeeded without durable audit intent")
			}
			current, found, err := db.GetAppSecret(test.secret)
			if err != nil || !found || current != base64.StdEncoding.EncodeToString(initial[test.secret]) {
				t.Fatalf("current secret changed after audit staging failure: found=%t err=%v", found, err)
			}
			previous, found, err := db.GetAppSecret(test.secret + "_previous")
			if err != nil || found || previous != "" {
				t.Fatalf("previous secret was stored without audit intent: found=%t err=%v", found, err)
			}
		})
	}
}

func TestSecretRotationCompletionKeepsRecoveryMarkerWhenAuditIntentFails(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "server.db")
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("installation_secret_rotation_pending", "pending-value"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("installation_secret_rotation_reason", "scheduled maintenance"); err != nil {
		t.Fatal(err)
	}
	triggerDB, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := triggerDB.Exec(`CREATE TRIGGER fail_rotation_completion_audit BEFORE INSERT ON audit_outbox BEGIN SELECT RAISE(ABORT, 'injected audit staging failure'); END`); err != nil {
		_ = triggerDB.Close()
		t.Fatal(err)
	}
	if err := triggerDB.Close(); err != nil {
		t.Fatal(err)
	}
	event := secretRotationAuditEvent("installation_secret", 7)
	if err := db.CompleteAppSecretRotationWithAudit(context.Background(), "installation_secret_rotation_pending", event); err == nil {
		t.Fatal("rotation completion succeeded without durable audit intent")
	}
	pending, found, err := db.GetAppSecret("installation_secret_rotation_pending")
	if err != nil || !found || pending != "pending-value" {
		t.Fatalf("recovery marker was cleared without audit intent: found=%t err=%v", found, err)
	}
	reason, found, err := db.GetAppSecret("installation_secret_rotation_reason")
	if err != nil || !found || reason != "scheduled maintenance" {
		t.Fatalf("rotation reason was cleared without audit intent: found=%t reason=%q err=%v", found, reason, err)
	}
}

func TestSecretRotationAuditEventIncludesOperatorReason(t *testing.T) {
	event := secretRotationAuditEvent("encryption_key", 30, "incident response")
	if event.Details["reason"] != "incident response" {
		t.Fatalf("audit reason = %v, want operator reason", event.Details["reason"])
	}
}

func TestPreviousInstallationSecretRejectsIncompleteGraceState(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	previous := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("p"), 32))
	if err := db.SetAppSecret("installation_secret_previous", previous); err != nil {
		t.Fatal(err)
	}
	if _, _, err := previousInstallationSecret(db); err == nil {
		t.Fatal("previous installation secret was accepted without its expiry")
	}
	if err := db.DeleteAppSecret("installation_secret_previous"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("installation_secret_previous_until", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := previousInstallationSecret(db); err == nil {
		t.Fatal("orphan installation-secret expiry was accepted")
	}
}

func TestPreviousEncryptionKeyRejectsIncompleteGraceState(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.InitializeProjectSecrets(); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("encryption_key_previous", "wrapped-value"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := previousEncryptionKey(db, bytes.Repeat([]byte("n"), 32)); err == nil {
		t.Fatal("previous encryption key was accepted without its expiry")
	}
	if err := db.DeleteAppSecret("encryption_key_previous"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("encryption_key_previous_until", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := previousEncryptionKey(db, bytes.Repeat([]byte("n"), 32)); err == nil {
		t.Fatal("orphan encryption-key expiry was accepted")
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
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), filepath.Join(configDir, "secrets.yml"), time.Now().UTC()); err != nil {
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

func TestInitializeAndRecoverRuntimeSecretsSupportsFirstStart(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	cfg, err := config.LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	secrets, previous, err := initializeAndRecoverRuntimeSecrets(context.Background(), cfg, db, filepath.Join(configDir, "security"), filepath.Join(configDir, "secrets.yml"), time.Now().UTC())
	if err != nil {
		t.Fatalf("initialize and recover first-start secrets: %v", err)
	}
	if len(previous) != 0 {
		t.Fatal("first start unexpectedly returned a previous installation secret")
	}
	for _, name := range []string{"installation_secret", "cookie_signing_key", "csrf_token_secret"} {
		if len(secrets[name]) != 32 {
			t.Errorf("first-start %s length = %d, want 32", name, len(secrets[name]))
		}
	}
}

func TestRecoverSecretRotationPromotesStagedKeyWithoutDatabaseRecoveryRows(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := config.LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	if err := config.SaveAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), oldKey); err != nil {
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
	if _, err := config.StageAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), newKey); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), filepath.Join(configDir, "secrets.yml"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatal("recovery did not activate the staged key")
	}
	previous, found, err := previousEncryptionKey(db, newKey)
	if err != nil || !found || !bytes.Equal(previous, oldKey) {
		t.Fatalf("previous key was not durably recoverable: found=%t err=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "secrets.yml.new")); !os.IsNotExist(err) {
		t.Fatalf("staged secrets file remains after recovery: %v", err)
	}
}

func TestRecoverSecretRotationRepairsMissingPreviousKeyRowsBeforePromotion(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := config.LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	if err := config.SaveAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), oldKey); err != nil {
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
	if _, err := config.StageAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), newKey); err != nil {
		t.Fatal(err)
	}
	pending, err := projectsecurity.EncryptAESGCM(oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("encryption_key_rotation_pending", base64.RawStdEncoding.EncodeToString(pending)); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), filepath.Join(configDir, "secrets.yml"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	previous, found, err := previousEncryptionKey(db, newKey)
	if err != nil || !found || !bytes.Equal(previous, oldKey) {
		t.Fatalf("recovery did not restore previous key state: found=%t err=%v", found, err)
	}
	if _, found, err := db.GetAppSecret("encryption_key_previous_until"); err != nil || !found {
		t.Fatalf("recovery did not restore previous key expiry: found=%t err=%v", found, err)
	}
}

func TestRecoverSecretRotationRepairsMissingPreviousRowsFromPendingValue(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := config.LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := config.SaveAtRestEncryptionKey(secretsPath, oldKey); err != nil {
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
	pending, err := projectsecurity.EncryptAESGCM(oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("encryption_key_rotation_pending", base64.RawStdEncoding.EncodeToString(pending)); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), secretsPath, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatalf("recovered active key = %q, want staged key", cfg.Secrets.Server.Security.EncryptionKey)
	}
	previous, found, err := previousEncryptionKey(db, newKey)
	if err != nil || !found || !bytes.Equal(previous, oldKey) {
		t.Fatalf("recovery did not restore previous key state: found=%t err=%v", found, err)
	}
	if _, found, err := db.GetAppSecret("encryption_key_previous_until"); err != nil || !found {
		t.Fatalf("recovery did not restore previous key expiry: found=%t err=%v", found, err)
	}
	if _, err := os.Stat(secretsPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("recovered staged file remains: %v", err)
	}
}

func TestFailedEncryptionRotationLeavesRecoverableStagedFile(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := config.LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	if err := config.SaveAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), oldKey); err != nil {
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
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rotateEncryptionKey(ctx, cfg, db, filepath.Join(configDir, "secrets.yml"), "cancelled test rotation"); err == nil {
		t.Fatal("rotation succeeded with a cancelled persistence context")
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	active, err := config.LoadFile(serverPath)
	if err != nil || active.Secrets.Server.Security.EncryptionKey != hex.EncodeToString(oldKey) {
		t.Fatalf("failed rotation changed active key: key=%q err=%v", active.Secrets.Server.Security.EncryptionKey, err)
	}
	stagedKey, _, found, err := config.LoadStagedAtRestEncryptionKey(secretsPath)
	if err != nil || !found || bytes.Equal(stagedKey, oldKey) {
		t.Fatalf("failed rotation did not retain a new staged key: found=%t err=%v", found, err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), secretsPath, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	currentKey, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	previous, found, err := previousEncryptionKey(db, currentKey)
	if err != nil || !found || !bytes.Equal(previous, oldKey) {
		t.Fatalf("staged rotation did not recover its previous key: found=%t err=%v", found, err)
	}
}

func TestRecoverSecretRotationDiscardsPreviousKeyWithoutNewKeySource(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := config.LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	if err := config.SaveAtRestEncryptionKey(filepath.Join(configDir, "secrets.yml"), oldKey); err != nil {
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
	if err := db.StoreEncryptionKeyRotationRecovery(context.Background(), base64.RawStdEncoding.EncodeToString(warm), base64.RawStdEncoding.EncodeToString(pending), time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteAppSecret("encryption_key_rotation_pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverSecretRotation(context.Background(), cfg, db, filepath.Join(configDir, "security"), filepath.Join(configDir, "secrets.yml"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"encryption_key_previous", "encryption_key_previous_until"} {
		if _, found, err := db.GetAppSecret(name); err != nil || found {
			t.Fatalf("incomplete recovery retained %s: found=%t err=%v", name, found, err)
		}
	}
}

func TestRecoverInstallationSecretRotationAfterDatabaseCommit(t *testing.T) {
	db, securityDir, cfg, oldSecret := newPGPCommandTestState(t)
	configDir := filepath.Dir(securityDir)
	cfg.Secrets.Server.Security.EncryptionKey = hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

	_, privateKey, _, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encryptedPrivateKey, err := projectsecurity.ProtectProjectPrivateKey(oldSecret, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privatePath := filepath.Join(securityDir, "pgp.priv.asc.enc")
	if err := writePrivateModeFile(privatePath, encryptedPrivateKey); err != nil {
		t.Fatal(err)
	}

	newSecret := []byte("abcdef0123456789abcdef0123456789")
	newValue := base64.StdEncoding.EncodeToString(newSecret)
	previousValue := base64.StdEncoding.EncodeToString(oldSecret)
	until := time.Now().UTC().Add(7 * 24 * time.Hour)
	if err := db.StoreInstallationSecretRotationRecovery(context.Background(), previousValue, newValue, until.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("installation_secret", newValue); err != nil {
		t.Fatal(err)
	}

	previous, err := recoverSecretRotation(context.Background(), cfg, db, securityDir, filepath.Join(configDir, "secrets.yml"), time.Now().UTC())
	if err != nil {
		t.Fatalf("recover committed installation-secret rotation: %v", err)
	}
	if !bytes.Equal(previous, oldSecret) {
		t.Fatal("recovery did not retain the previous installation secret during grace")
	}
	now := time.Now().UTC()
	previousWorkflow := &server.ContactWorkflow{InstallationSecret: oldSecret}
	activeWorkflow := &server.ContactWorkflow{
		InstallationSecret:              newSecret,
		PreviousInstallationSecret:      previous,
		PreviousInstallationSecretUntil: until,
	}
	previousID := previousWorkflow.SecurityID(now)
	if _, valid := activeWorkflow.ValidSecurityID(previousID, now); !valid {
		t.Fatal("recovery did not preserve security IDs issued with the previous installation secret")
	}
	currentID := activeWorkflow.SecurityID(now)
	if currentID == previousID {
		t.Fatal("new security IDs were not switched to the active installation secret")
	}
	if _, valid := activeWorkflow.ValidSecurityID(currentID, now); !valid {
		t.Fatal("active installation secret did not validate new security IDs")
	}
	if _, valid := activeWorkflow.ValidSecurityID(previousID, until.Add(time.Nanosecond)); valid {
		t.Fatal("previous installation secret remained valid after its grace period")
	}
	currentValue, found, err := db.GetAppSecret("installation_secret")
	if err != nil || !found || currentValue != newValue {
		t.Fatalf("current installation secret = %q, found=%t err=%v", currentValue, found, err)
	}
	if _, found, err := db.GetAppSecret("installation_secret_rotation_pending"); err != nil || found {
		t.Fatalf("pending installation-secret state remains: found=%t err=%v", found, err)
	}
	rotatedPrivateKey, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := projectsecurity.UnlockProjectPrivateKey(newSecret, rotatedPrivateKey)
	if err != nil || !bytes.Equal(plaintext, privateKey) {
		t.Fatalf("recovered PGP private key does not open with the active secret: err=%v", err)
	}
	if _, err := projectsecurity.UnlockProjectPrivateKey(oldSecret, rotatedPrivateKey); err == nil {
		t.Fatal("recovered PGP private key is still protected by the previous secret")
	}
}

func TestRebaseProjectPrivateKeyUsesPinnedSecurityDirectory(t *testing.T) {
	_, originalSecurityDir, cfg, oldSecret := newPGPCommandTestState(t)
	newSecret := []byte("abcdef0123456789abcdef0123456789")
	_, privateKey, _, err := projectsecurity.GenerateProjectKey(projectPGPIdentity(cfg), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := projectsecurity.ProtectProjectPrivateKey(oldSecret, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privatePath := filepath.Join(originalSecurityDir, "pgp.priv.asc.enc")
	if err := writePrivateModeFile(privatePath, encrypted); err != nil {
		t.Fatal(err)
	}

	configDir := t.TempDir()
	linkPath := filepath.Join(configDir, "security")
	secondSecurityDir := filepath.Join(t.TempDir(), "security")
	if err := os.Mkdir(secondSecurityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(originalSecurityDir, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	pinnedSecurityDir, err := resolveProjectPGPSecurityDir(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondSecurityDir, linkPath); err != nil {
		t.Fatal(err)
	}

	if err := rebaseProjectPrivateKey(pinnedSecurityDir, oldSecret, newSecret); err != nil {
		t.Fatal(err)
	}
	rebased, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectsecurity.UnlockProjectPrivateKey(newSecret, rebased); err != nil {
		t.Fatalf("pinned PGP private key was not re-encrypted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secondSecurityDir, "pgp.priv.asc.enc")); !os.IsNotExist(err) {
		t.Fatalf("retargeted PGP directory received a private key: %v", err)
	}
}

func TestAtomicPrivateWriteRefusesNestedSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "external-key")
	link := filepath.Join(root, "pgp.priv.asc.enc")
	if err := os.WriteFile(target, []byte("existing key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := atomicPrivateWrite(link, []byte("replacement key")); err == nil {
		t.Fatal("atomicPrivateWrite replaced a nested symlink")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("private-key symlink was replaced: info=%v err=%v", info, err)
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != "existing key" {
		t.Fatalf("symlink target changed: contents=%q err=%v", contents, err)
	}
}
