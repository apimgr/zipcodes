package database

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
)

func TestInitializeProjectSecretsCreatesAndPreservesSecrets(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	first, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 3 {
		t.Fatalf("initialized %d secrets, want 3", len(first))
	}
	for _, name := range generatedSecretNames {
		if len(first[name]) != 32 {
			t.Errorf("%s has %d bytes, want 32", name, len(first[name]))
		}
	}

	second, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range generatedSecretNames {
		if string(first[name]) != string(second[name]) {
			t.Errorf("%s changed during repeated initialization", name)
		}
	}
}

func TestRotateAppSecretAtomicallyStoresPreviousAndCurrentValues(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetAppSecret("csrf_token_secret", "old-value"); err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := db.RotateAppSecret(context.Background(), "csrf_token_secret", "old-value", "new-value", until); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"csrf_token_secret":                "new-value",
		"csrf_token_secret_previous":       "old-value",
		"csrf_token_secret_previous_until": until,
	} {
		got, found, err := db.GetAppSecret(name)
		if err != nil || !found || got != want {
			t.Errorf("%s = %q, found=%t err=%v; want %q", name, got, found, err, want)
		}
	}
}

func TestRotateAppSecretRejectsStalePreviousValueWithoutPartialWrites(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetAppSecret("csrf_token_secret", "current-value"); err != nil {
		t.Fatal(err)
	}
	err = db.RotateAppSecret(context.Background(), "csrf_token_secret", "stale-value", "next-value", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
	if err == nil {
		t.Fatal("rotation accepted a stale previous value")
	}
	if _, found, err := db.GetAppSecret("csrf_token_secret_previous"); err != nil || found {
		t.Fatalf("failed rotation left a previous value: found=%t err=%v", found, err)
	}
	current, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil || !found || current != "current-value" {
		t.Fatalf("failed rotation changed current value: %q found=%t err=%v", current, found, err)
	}
}

func TestRotateAppSecretRollsBackInjectedUpdateFailure(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	initial, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TRIGGER fail_csrf_secret_rotation BEFORE UPDATE ON app_secrets WHEN OLD.name='csrf_token_secret' BEGIN SELECT RAISE(ABORT, 'injected rotation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.RotateAppSecret(context.Background(), "csrf_token_secret", base64.StdEncoding.EncodeToString(initial["csrf_token_secret"]), base64.StdEncoding.EncodeToString(make([]byte, 32)), time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)); err == nil {
		t.Fatal("rotation succeeded despite injected database update failure")
	}
	current, found, err := db.GetAppSecret("csrf_token_secret")
	if err != nil || !found || current != base64.StdEncoding.EncodeToString(initial["csrf_token_secret"]) {
		t.Fatalf("failed rotation changed current secret: found=%t err=%v", found, err)
	}
	for _, name := range []string{"csrf_token_secret_previous", "csrf_token_secret_previous_until"} {
		if _, found, err := db.GetAppSecret(name); err != nil || found {
			t.Fatalf("failed rotation left %s: found=%t err=%v", name, found, err)
		}
	}
}

func TestRemoveExpiredPreviousSecretRequiresPairAndDeletesExpiredRows(t *testing.T) {
	for _, test := range []struct {
		name       string
		previous   bool
		until      bool
		isExpired  bool
		wantRemove bool
		wantError  bool
	}{
		{name: "expired pair", previous: true, until: true, isExpired: true, wantRemove: true},
		{name: "active pair", previous: true, until: true},
		{name: "missing previous", until: true, isExpired: true, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.InitializeProjectSecrets(); err != nil {
				t.Fatal(err)
			}
			if test.previous {
				if err := db.SetAppSecret("csrf_token_secret_previous", "old"); err != nil {
					t.Fatal(err)
				}
			}
			if test.until {
				expires := time.Now().UTC().Add(time.Hour)
				if test.isExpired {
					expires = expires.Add(-2 * time.Hour)
				}
				if err := db.SetAppSecret("csrf_token_secret_previous_until", expires.Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			}
			removed, err := db.RemoveExpiredPreviousSecret(context.Background(), "csrf_token_secret", time.Now().UTC())
			if (err != nil) != test.wantError || removed != test.wantRemove {
				t.Fatalf("RemoveExpiredPreviousSecret() = %t, %v; want %t, error=%t", removed, err, test.wantRemove, test.wantError)
			}
			_, previousFound, previousErr := db.GetAppSecret("csrf_token_secret_previous")
			_, untilFound, untilErr := db.GetAppSecret("csrf_token_secret_previous_until")
			wantFound := !test.wantRemove && test.previous
			if previousErr != nil || untilErr != nil || previousFound != wantFound || untilFound != (!test.wantRemove && test.until) {
				t.Fatalf("previous rows after cleanup: key=%t expiry=%t errors=%v/%v", previousFound, untilFound, previousErr, untilErr)
			}
		})
	}
}

func TestSecretRotationRecoveryRecordsRollBackInjectedInsertFailure(t *testing.T) {
	tests := []struct {
		name       string
		failureKey string
		keys       []string
		store      func(*DB) error
	}{
		{
			name:       "installation secret",
			failureKey: "installation_secret_rotation_pending",
			keys:       []string{"installation_secret_previous", "installation_secret_previous_until", "installation_secret_rotation_pending"},
			store: func(db *DB) error {
				return db.StoreInstallationSecretRotationRecovery(context.Background(), "previous", "pending", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
			},
		},
		{
			name:       "encryption key",
			failureKey: "encryption_key_rotation_pending",
			keys:       []string{"encryption_key_previous", "encryption_key_previous_until", "encryption_key_rotation_pending"},
			store: func(db *DB) error {
				return db.StoreEncryptionKeyRotationRecovery(context.Background(), "previous", "pending", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db, err := Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			statement := `CREATE TRIGGER fail_secret_recovery BEFORE INSERT ON app_secrets WHEN NEW.name='` + test.failureKey + `' BEGIN SELECT RAISE(ABORT, 'injected recovery failure'); END`
			if _, err := db.conn.ExecContext(context.Background(), statement); err != nil {
				t.Fatal(err)
			}
			if err := test.store(db); err == nil {
				t.Fatal("recovery-state write succeeded despite injected database failure")
			}
			for _, key := range test.keys {
				if _, found, err := db.GetAppSecret(key); err != nil || found {
					t.Errorf("failed recovery left %s: found=%t err=%v", key, found, err)
				}
			}
		})
	}
}

func TestReencryptAtRestMigratesTokensAndSecurityReportData(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	oldKey := make([]byte, 32)
	newKey := make([]byte, 32)
	oldKey[0], newKey[0] = 1, 2
	encrypt := func(value string) []byte {
		ciphertext, encryptErr := projectsecurity.EncryptAESGCM(oldKey, []byte(value))
		if encryptErr != nil {
			t.Fatal(encryptErr)
		}
		return ciphertext
	}
	tokenCiphertext := encrypt("own_rotation_test")
	encodedToken := base64.RawStdEncoding.EncodeToString(tokenCiphertext)
	tokenID, err := NewAPITokenID()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("owner-rotation", APIToken{
		ID: tokenID, Kind: "primary", Scope: "global", TokenHash: "rotation-token-hash",
		TokenPrefix: "own_rotation", TokenLast4: "test", TokenEnc: encodedToken,
	}); err != nil {
		t.Fatal(err)
	}
	bodyCiphertext := encrypt("encrypted report body")
	contactCiphertext := encrypt("encrypted contact")
	if err := db.CreateSecurityReport(t.Context(), SecurityReport{
		TrackingID: "0123456789abcdef", IDWindow: 1, Severity: "high", Component: "API",
		BodyEncrypted: bodyCiphertext, BodyAlgorithm: "aes-256-gcm", ContactEncrypted: contactCiphertext, TokenHash: "report-token-hash",
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := db.ReencryptAtRest(t.Context(), newKey, oldKey)
	if err != nil || changed != 3 {
		t.Fatalf("ReencryptAtRest() = %d, %v; want 3 encrypted values", changed, err)
	}
	var storedToken string
	if err := db.conn.QueryRowContext(t.Context(), `SELECT token_enc FROM api_tokens WHERE id=?`, tokenID).Scan(&storedToken); err != nil {
		t.Fatal(err)
	}
	decodedToken, err := base64.RawStdEncoding.DecodeString(storedToken)
	if err != nil {
		t.Fatal(err)
	}
	if plaintext, err := projectsecurity.DecryptAESGCM(newKey, decodedToken); err != nil || string(plaintext) != "own_rotation_test" {
		t.Fatalf("rotated token plaintext = %q, %v", plaintext, err)
	}
	var storedBody, storedContact []byte
	if err := db.conn.QueryRowContext(t.Context(), `SELECT body_enc,contact_enc FROM security_reports WHERE tracking_id=?`, "0123456789abcdef").Scan(&storedBody, &storedContact); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		ciphertext []byte
		want       string
	}{{"report body", storedBody, "encrypted report body"}, {"contact", storedContact, "encrypted contact"}} {
		plaintext, err := projectsecurity.DecryptAESGCM(newKey, test.ciphertext)
		if err != nil || string(plaintext) != test.want {
			t.Errorf("rotated %s plaintext = %q, %v", test.name, plaintext, err)
		}
	}
}

func TestInitializeProjectSecretsRejectsInvalidStoredSecret(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetAppSecret("installation_secret", "invalid"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitializeProjectSecrets(); err == nil {
		t.Fatal("invalid persisted secret was accepted")
	}
}

func TestExportAndReplaceAppSecrets(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetAppSecret("installation_secret", "backup-value"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSecret("installation_secret_previous", "previous-value"); err != nil {
		t.Fatal(err)
	}
	secrets, err := db.ExportAppSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 2 || secrets["installation_secret"] != "backup-value" {
		t.Fatalf("exported application secrets = %#v", secrets)
	}
	if err := db.ReplaceAppSecrets(map[string]string{"installation_secret": "restored-value"}); err != nil {
		t.Fatal(err)
	}
	secrets, err = db.ExportAppSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 || secrets["installation_secret"] != "restored-value" {
		t.Fatalf("restored application secrets = %#v", secrets)
	}
}

func TestIsEmptyIgnoresApplicationSecretsButIncludesApplicationRows(t *testing.T) {
	manager, err := logging.Configure(t.TempDir(), logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetAppSecret("installation_secret", "secret"); err != nil {
		t.Fatal(err)
	}
	empty, err := db.IsEmpty(t.Context())
	if err != nil || !empty {
		t.Fatalf("IsEmpty with only app secrets = %v, %v", empty, err)
	}
	if _, err := db.conn.ExecContext(t.Context(), `INSERT INTO owners(id) VALUES(?)`, "restore-seed-owner"); err != nil {
		t.Fatal(err)
	}
	empty, err = db.IsEmpty(t.Context())
	if err != nil || empty {
		t.Fatalf("IsEmpty with an application owner = %v, %v", empty, err)
	}
}

func TestSQLiteSnapshotColumnsUsesApplicationTableSchema(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	columns, err := sqliteSnapshotColumns(t.Context(), db.conn.DB, "app_secrets")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"name", "value", "updated_at"}
	if len(columns) != len(want) {
		t.Fatalf("application-secret columns = %v, want %v", columns, want)
	}
	for index := range want {
		if columns[index] != want[index] {
			t.Fatalf("application-secret columns = %v, want %v", columns, want)
		}
	}
}
