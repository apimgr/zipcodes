package app

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/data"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/server"
)

func TestPrepareStartupDatabaseInitializesSecretsIdempotently(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	db, err := database.InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, _, err := db.EnsureTemplateVersion(config.TemplateVersion); err != nil {
		t.Fatal(err)
	}

	if err := prepareStartupDatabase(configPath, false, "", db); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"installation_secret", "cookie_signing_key", "csrf_token_secret"} {
		first, found, err := db.GetAppSecret(name)
		decoded, decodeErr := base64.StdEncoding.DecodeString(first)
		if err != nil || !found || decodeErr != nil || len(decoded) != 32 {
			t.Fatalf("first %s length = %d, found=%t, error = %v", name, len(decoded), found, err)
		}
	}
	if err := prepareStartupDatabase(configPath, false, "", db); err != nil {
		t.Fatal(err)
	}
	if err := refreshRuntimeCSRFSecretKeys(db, time.Now().UTC()); err != nil {
		t.Fatalf("load initialized CSRF secret: %v", err)
	}
	app := server.New(db, config.DefaultConfig(), "127.0.0.1", "8080", "test", "", "test", nil)
	get := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	get.Header.Set("Accept", "text/html")
	getResponse := httptest.NewRecorder()
	app.Router().ServeHTTP(getResponse, get)
	var csrfCookie *http.Cookie
	for _, cookie := range getResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrfCookie == nil || !strings.Contains(getResponse.Body.String(), `name="csrf_token" value="`+csrfCookie.Value+`"`) {
		t.Fatalf("initialized CSRF secret did not issue a matching form token and cookie: status=%d cookie=%v body=%q", getResponse.Code, csrfCookie, getResponse.Body.String())
	}
	form := url.Values{"csrf_token": {csrfCookie.Value}}
	post := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	post.Header.Set("Accept", "text/html")
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(csrfCookie)
	postResponse := httptest.NewRecorder()
	app.Router().ServeHTTP(postResponse, post)
	if postResponse.Code != http.StatusSeeOther {
		t.Fatalf("POST with startup-initialized CSRF secret = %d, want %d: %s", postResponse.Code, http.StatusSeeOther, postResponse.Body.String())
	}
}

func TestPrepareStartupDatabaseResetsDatabaseWhenConfigurationIsOutdated(t *testing.T) {
	db, err := database.InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-before-config-reset", database.APIToken{
		Kind: "primary", TokenHash: "owner-before-config-reset-hash", TokenPrefix: "own_12345678",
		TokenLast4: "5678", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if err := prepareStartupDatabase("", true, "202601010000", db); err != nil {
		t.Fatal(err)
	}
	if count, legacyCount, err := db.CountOwnerTokens("owner-before-config-reset"); err != nil || count != 0 || legacyCount != 0 {
		t.Fatalf("owner tokens after outdated configuration reset = %d/%d, error = %v", count, legacyCount, err)
	}
	version, reset, err := db.EnsureTemplateVersion(config.TemplateVersion)
	if err != nil || reset || version != config.TemplateVersion {
		t.Fatalf("database template version after configuration reset = %q, error = %v", version, err)
	}
}

func TestFinishStartupDatabaseRetriesEmbeddedDatasetFailure(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	db, err := database.InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	audit := func(*database.DB) error { return nil }
	if err := finishStartupDatabase(configPath, false, "", db, []byte("not json"), audit); err == nil {
		t.Fatal("invalid embedded data did not fail database initialization")
	}
	zipcodeData, err := data.ReadFile("zipcodes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := finishStartupDatabase(configPath, false, "", db, zipcodeData, audit); err != nil {
		t.Fatalf("retry with valid embedded data: %v", err)
	}
	stats, err := db.GetStats()
	if err != nil || stats["total_zipcodes"] == 0 {
		t.Fatalf("seeded database stats = %v, error = %v", stats, err)
	}
}

func TestRecordGeneratedSecretAuditsRetriesFromFirstKey(t *testing.T) {
	keys := []string{"server.operator_token", "security.encryption_key", "metric.prometheus.token"}
	recorded := make(map[string]struct{}, len(keys))
	var attempted []string
	transient := errors.New("audit file unavailable")
	failedOnce := false
	err := recordGeneratedSecretAudits(keys, recorded, func(key string) error {
		attempted = append(attempted, key)
		if key == "security.encryption_key" && !failedOnce {
			failedOnce = true
			return transient
		}
		return nil
	})
	if !errors.Is(err, transient) || !reflect.DeepEqual(attempted, []string{"server.operator_token", "security.encryption_key"}) {
		t.Fatalf("first generated-secret audit error=%v attempts=%v", err, attempted)
	}
	attempted = nil
	if err := recordGeneratedSecretAudits(keys, recorded, func(key string) error {
		attempted = append(attempted, key)
		return nil
	}); err != nil {
		t.Fatalf("retry generated-secret audits: %v", err)
	}
	wantRetry := []string{"security.encryption_key", "metric.prometheus.token"}
	if !reflect.DeepEqual(attempted, wantRetry) {
		t.Fatalf("retry audit order=%v, want %v", attempted, wantRetry)
	}
}

func TestPersistPortBestEffortKeepsSelectedPortOnWriteFailure(t *testing.T) {
	persistErr := errors.New("configuration directory is read-only")
	var persisted string
	var warning error
	persistPortBestEffort("64567", func(port string) error {
		persisted = port
		return persistErr
	}, func(err error) { warning = err })
	if persisted != "64567" || !errors.Is(warning, persistErr) {
		t.Fatalf("persisted port=%q warning=%v", persisted, warning)
	}

	warning = nil
	persistPortBestEffort("64567", func(string) error { return nil }, func(err error) { warning = err })
	if warning != nil {
		t.Fatalf("successful persistence warned: %v", warning)
	}
}
