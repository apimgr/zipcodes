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
	if err := db.RecordAuditEvent("test", "restore-seed", "", "", "", nil, true); err != nil {
		t.Fatal(err)
	}
	empty, err = db.IsEmpty(t.Context())
	if err != nil || empty {
		t.Fatalf("IsEmpty with an audit record = %v, %v", empty, err)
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
