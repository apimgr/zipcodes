package app

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apimgr/zipcodes/src/data"
	"github.com/apimgr/zipcodes/src/database"
)

func TestPrepareStartupDatabaseInitializesSecretsIdempotently(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	db, err := database.InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err := prepareStartupDatabase(configPath, db); err != nil {
		t.Fatal(err)
	}
	first, found, err := db.GetAppSecret("installation_secret")
	decoded, decodeErr := base64.StdEncoding.DecodeString(first)
	if err != nil || !found || decodeErr != nil || len(decoded) != 32 {
		t.Fatalf("first installation secret length = %d, found=%t, error = %v", len(decoded), found, err)
	}
	if err := prepareStartupDatabase(configPath, db); err != nil {
		t.Fatal(err)
	}
	second, found, err := db.GetAppSecret("installation_secret")
	if err != nil || !found || second != first {
		t.Fatalf("retry changed installation secret: first=%s second=%s found=%t error=%v", first, second, found, err)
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
	if err := finishStartupDatabase(configPath, db, []byte("not json"), audit); err == nil {
		t.Fatal("invalid embedded data did not fail database initialization")
	}
	zipcodeData, err := data.ReadFile("zipcodes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := finishStartupDatabase(configPath, db, zipcodeData, audit); err != nil {
		t.Fatalf("retry with valid embedded data: %v", err)
	}
	stats, err := db.GetStats()
	if err != nil || stats["total_zipcodes"] == 0 {
		t.Fatalf("seeded database stats = %v, error = %v", stats, err)
	}
}

func TestRecordGeneratedSecretAuditsRetriesFromFirstKey(t *testing.T) {
	keys := []string{"server.token", "server.security.encryption_key", "server.metrics.auth.tokens.prometheus"}
	recorded := make(map[string]struct{}, len(keys))
	var attempted []string
	transient := errors.New("audit file unavailable")
	failedOnce := false
	err := recordGeneratedSecretAudits(keys, recorded, func(key string) error {
		attempted = append(attempted, key)
		if key == "server.security.encryption_key" && !failedOnce {
			failedOnce = true
			return transient
		}
		return nil
	})
	if !errors.Is(err, transient) || !reflect.DeepEqual(attempted, []string{"server.token", "server.security.encryption_key"}) {
		t.Fatalf("first generated-secret audit error=%v attempts=%v", err, attempted)
	}
	attempted = nil
	if err := recordGeneratedSecretAudits(keys, recorded, func(key string) error {
		attempted = append(attempted, key)
		return nil
	}); err != nil {
		t.Fatalf("retry generated-secret audits: %v", err)
	}
	wantRetry := []string{"server.security.encryption_key", "server.metrics.auth.tokens.prometheus"}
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
