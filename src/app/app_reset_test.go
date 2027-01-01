package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/specversion"
	"github.com/apimgr/zipcodes/src/database"
)

func TestResetDirectoryContentsPreservesNamedPathsAndDoesNotFollowNestedLinks(t *testing.T) {
	root := t.TempDir()
	keptDir := filepath.Join(root, "ssl")
	removedDir := filepath.Join(root, "old")
	linkTarget := filepath.Join(t.TempDir(), "external")
	for _, dir := range []string{keptDir, removedDir, linkTarget} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keptFile := filepath.Join(keptDir, "ca.pem")
	removedFile := filepath.Join(removedDir, "state.db")
	targetFile := filepath.Join(linkTarget, "must-stay")
	for _, path := range []string{keptFile, removedFile, targetFile} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(linkTarget, filepath.Join(root, "external-link")); err != nil {
		t.Fatal(err)
	}
	if err := resetDirectoryContents(root, "ssl"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{keptFile, targetFile} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("preserved file %q is unavailable: %v", path, err)
		}
	}
	for _, path := range []string{removedDir, filepath.Join(root, "external-link")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("reset entry %q remains, stat error = %v", path, err)
		}
	}
}

func TestStartupResetDirectoryWipePreservesInstanceLock(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(configDir, "instance.lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "stale.yml"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wipeStartupResetDirectories(configDir, dataDir, "", "", "", false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(lockPath); err != nil || string(data) != "lock" {
		t.Fatalf("instance lock was not preserved: data=%q error=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(configDir, "stale.yml")); !os.IsNotExist(err) {
		t.Fatalf("stale config entry remains after reset: %v", err)
	}
}

func TestStartupResetLeavesHandWrittenFirstRunUntouched(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	contents := []byte("server:\n  title: operator configuration\ndb:\n  driver: sqlite\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data")
	result, err := runStartupAppReset(context.Background(), configPath, configDir, dataDir, filepath.Join(root, "logs"), filepath.Join(root, "cache"), filepath.Join(root, "backup"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Started || result.Completed {
		t.Fatalf("first-run reset result = %#v, want no reset", result)
	}
	after, err := os.ReadFile(configPath)
	if err != nil || string(after) != string(contents) {
		t.Fatalf("first-run configuration changed: data=%q error=%v", after, err)
	}
	for _, path := range []string{filepath.Join(configDir, "secrets.yml"), filepath.Join(dataDir, "db", "server.db")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("first-run reset created %q: %v", path, err)
		}
	}
}

func TestAppDataExistsDistinguishesFirstRunFromPriorState(t *testing.T) {
	root := t.TempDir()
	if appDataExists(root) {
		t.Fatal("empty data directory was treated as prior application state")
	}
	if err := os.WriteFile(filepath.Join(root, "state.json"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !appDataExists(root) {
		t.Fatal("application data file was not recognized")
	}
}

func TestResetDirectoryContentsKeepsAppPathSymlink(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "config-link")
	target := filepath.Join(t.TempDir(), "config-target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.yml", "server.d", "ssl"} {
		path := filepath.Join(target, name)
		if name == "server.d" || name == "ssl" {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("preserved"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, root); err != nil {
		t.Fatal(err)
	}
	if err := resetDirectoryContents(root, "server.yml", "ssl"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(root); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("app config path is no longer a symlink: info=%v error=%v", info, err)
	}
	for _, name := range []string{"server.yml", "ssl"} {
		if _, err := os.Stat(filepath.Join(target, name)); err != nil {
			t.Errorf("preserved app entry %q is unavailable: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(target, "server.d")); !os.IsNotExist(err) {
		t.Errorf("drop-in directory remains after reset: %v", err)
	}
}

func TestResetLinkedDirectoryRemovesOnlyNamedAppEntries(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "data-link")
	target := filepath.Join(t.TempDir(), "data-target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"assets", "operator-data"} {
		if err := os.Mkdir(filepath.Join(target, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, root); err != nil {
		t.Fatal(err)
	}
	if err := resetAppOwnedDirectory(root, map[string]struct{}{"assets": {}}, "tor", "i2p"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(root); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("app data path is no longer a symlink: info=%v error=%v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(target, "assets")); !os.IsNotExist(err) {
		t.Fatalf("known application entry remains: %v", err)
	}
	if info, err := os.Stat(filepath.Join(target, "operator-data")); err != nil || !info.IsDir() {
		t.Fatalf("unknown linked-directory entry was not preserved: info=%v error=%v", info, err)
	}
}

func TestStartupResetWipeRemovesKnownLinkedApplicationData(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "data-link")
	target := filepath.Join(t.TempDir(), "data-target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"assets", "db", "backup", "security", "update", "cli", "web", "maintenance-state.json", "tor", "i2p", "operator-data"} {
		path := filepath.Join(target, name)
		if name == "maintenance-state.json" {
			if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, root); err != nil {
		t.Fatal(err)
	}
	if err := wipeStartupResetDirectories("", root, "", "", "", false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"assets", "db", "backup", "security", "update", "cli", "web", "maintenance-state.json"} {
		if _, err := os.Lstat(filepath.Join(target, name)); !os.IsNotExist(err) {
			t.Errorf("known application entry %q remains: %v", name, err)
		}
	}
	for _, name := range []string{"tor", "i2p", "operator-data"} {
		if info, err := os.Stat(filepath.Join(target, name)); err != nil || !info.IsDir() {
			t.Errorf("preserved entry %q is unavailable: info=%v error=%v", name, info, err)
		}
	}
}

func TestStartupNodeResetPreservesCurrentLocalDatabase(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(dataDir, "db")
	for _, directory := range []string{configDir, databaseDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	db, err := database.InitializeWithPool(databasePath, 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("owner-current-database", database.APIToken{
		Kind: "primary", TokenHash: "current-database-token", TokenPrefix: "own_current",
		TokenLast4: "1234", TokenEnc: "encrypted-current-token",
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	contents := "server:\n  spec_version: '202001010000'\ndb:\n  driver: sqlite\n  url: " + databasePath + "\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := runStartupAppReset(context.Background(), configPath, configDir, dataDir, filepath.Join(dataDir, "logs"), filepath.Join(dataDir, "cache"), filepath.Join(dataDir, "backup"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || !result.Started {
		t.Fatalf("startup reset result = %#v", result)
	}
	if _, err := os.Stat(databasePath); err != nil {
		t.Fatalf("current local database was removed: %v", err)
	}
	db, err = database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if token, err := db.APITokenByHash("current-database-token"); err != nil || token.OwnerID != "owner-current-database" {
		t.Fatalf("current local database token after node reset = %#v, error=%v", token, err)
	}
}

func TestStartupResetReconfiguresNodeAndPreservesExternalSQLite(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	for _, directory := range []string{configDir, dataDir} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	externalDatabase := filepath.Join(root, "operator-database.db")
	store, err := sql.Open("sqlite", externalDatabase)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE server_state (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO server_state(key,value,updated_at) VALUES('server.spec_version','` + specversion.Current + `','now')`,
		`CREATE TABLE operator_data (value TEXT NOT NULL)`,
		`INSERT INTO operator_data(value) VALUES('preserve')`,
	} {
		if _, err := store.Exec(statement); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	contents := "server:\n  spec_version: '202001010000'\ndb:\n  driver: sqlite\n  url: " + externalDatabase + "\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	staleData := filepath.Join(dataDir, "old-state")
	if err := os.WriteFile(staleData, []byte("remove"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := runStartupAppReset(context.Background(), configPath, configDir, dataDir, filepath.Join(dataDir, "logs"), filepath.Join(dataDir, "cache"), filepath.Join(dataDir, "backup"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Started || !result.Completed {
		t.Fatalf("startup reset result = %#v, want completed reset", result)
	}
	if _, err := os.Stat(staleData); !os.IsNotExist(err) {
		t.Fatalf("stale node data remains: %v", err)
	}
	resetConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(resetConfig), "spec_version") || !strings.Contains(string(resetConfig), externalDatabase) {
		t.Fatalf("server config after reset = %s", resetConfig)
	}
	store, err = sql.Open("sqlite", externalDatabase)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close external SQLite after reset: %v", err)
		}
	}()
	var value string
	if err := store.QueryRow(`SELECT value FROM operator_data`).Scan(&value); err != nil || value != "preserve" {
		t.Fatalf("external operator data after reset = %q, error = %v", value, err)
	}
	if _, exists, err := database.ReadSpecVersion(context.Background(), database.SpecVersionProbe{Driver: "sqlite", SQLitePath: externalDatabase}); err != nil || !exists {
		t.Fatalf("external application database probe after node reset exists=%t error=%v", exists, err)
	}
}

func TestStartupResetPreservesCurrentLinkedSQLiteTarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(dataDir, "db")
	for _, directory := range []string{configDir, databaseDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(root, "linked-target.db")
	store, err := sql.Open("sqlite", target)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE server_state (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO server_state(key,value,updated_at) VALUES('server.spec_version','` + specversion.Current + `','now')`,
	} {
		if _, err := store.Exec(statement); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	if err := os.Symlink(target, databasePath); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	contents := "server:\n  spec_version: '202001010000'\ndb:\n  driver: sqlite\n  url: " + databasePath + "\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := runStartupAppReset(context.Background(), configPath, configDir, dataDir, filepath.Join(root, "logs"), filepath.Join(root, "cache"), filepath.Join(root, "backup"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed {
		t.Fatalf("startup reset result = %#v, want completed reset", result)
	}
	for _, path := range []string{databasePath, target} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("current linked database artifact %q is unavailable: %v", path, err)
		}
	}
	store, err = sql.Open("sqlite", target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var recorded string
	if err := store.QueryRow(`SELECT value FROM server_state WHERE key='server.spec_version'`).Scan(&recorded); err != nil || recorded != specversion.Current {
		t.Fatalf("current linked database record after node reset = %q, error=%v", recorded, err)
	}
}

func TestRemoveLinkedSQLiteFilesDeletesTargetAndSidecars(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "database.db")
	if err := os.WriteFile(target, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if err := os.WriteFile(target+suffix, []byte("sidecar"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := removeLinkedSQLiteFiles(link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target, target + "-journal", target + "-wal", target + "-shm"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("linked database artifact %q remains: %v", path, err)
		}
	}
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("linked database path should remain until the containing reset: %v", err)
	}
}
