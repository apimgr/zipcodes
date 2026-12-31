package paths

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestDirectoryOverridesAndDefaults(t *testing.T) {
	t.Setenv("CONFIG_DIR", "/tmp/config-override")
	t.Setenv("DATA_DIR", "/tmp/data-override")
	t.Setenv("LOG_DIR", "/tmp/logs-override")
	t.Setenv("CACHE_DIR", "/tmp/cache-override")
	if GetConfigDir("zipcodes") != "/tmp/config-override" || GetDataDir("zipcodes") != "/tmp/data-override" || GetLogsDir("zipcodes") != "/tmp/logs-override" || GetCacheDir("zipcodes") != "/tmp/cache-override" {
		t.Fatal("directory overrides were ignored")
	}
	t.Setenv("CONFIG_DIR", "")
	t.Setenv("DATA_DIR", "")
	t.Setenv("LOG_DIR", "")
	t.Setenv("CACHE_DIR", "")
	if GetConfigDir("zipcodes") == "" || GetDataDir("zipcodes") == "" || GetLogsDir("zipcodes") == "" || GetCacheDir("zipcodes") == "" {
		t.Fatal("default directories were empty")
	}
	if got := capitalize(""); got != "" {
		t.Fatalf("capitalize(empty) = %q", got)
	}
	if got := capitalize("zipcodes"); got != "Zipcodes" {
		t.Fatalf("capitalize = %q", got)
	}
	path := filepath.Join(t.TempDir(), "nested", "directory")
	if err := EnsureDir(path); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("EnsureDir result: %v", err)
	}
}

func TestEnsureDirWithCreatedReportsOnlyNewDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "directory")
	created, err := EnsureDirWithCreated(path)
	if err != nil || !created {
		t.Fatalf("EnsureDirWithCreated() = %t, %v; want true, nil", created, err)
	}
	created, err = EnsureDirWithCreated(path)
	if err != nil || created {
		t.Fatalf("EnsureDirWithCreated(existing) = %t, %v; want false, nil", created, err)
	}
}

func TestWindowsSystemConfigDirectoryMatchesPlatformContract(t *testing.T) {
	want := filepath.Join("ProgramData", "apimgr", "zipcodes", "config")
	if got := windowsSystemConfigDir("ProgramData", "apimgr", "zipcodes"); got != want {
		t.Fatalf("Windows system config directory = %q, want %q", got, want)
	}
}

func TestSafeDirPathPreservesAbsolutePathsAndRejectsTraversal(t *testing.T) {
	absolute := filepath.Join(string(filepath.Separator), "var", "lib", "zipcodes")
	got, err := SafeDirPath(absolute)
	if err != nil || got != absolute {
		t.Fatalf("SafeDirPath(%q) = %q, %v", absolute, got, err)
	}
	if got, err := SafeDirPath(filepath.Join("relative", "directory")); err != nil || !filepath.IsAbs(got) {
		t.Fatalf("SafeDirPath(relative) = %q, %v; expected absolute path", got, err)
	}
	for _, invalid := range []string{"", "../outside", "nested/../outside", "bad\x00path", "bad\npath"} {
		if got, err := SafeDirPath(invalid); err == nil {
			t.Errorf("SafeDirPath(%q) = %q, nil; expected error", invalid, got)
		}
	}
}

func TestLogDirectoryUsesTheDocumentedOverride(t *testing.T) {
	t.Setenv("LOGS_DIR", "/tmp/legacy-logs")
	t.Setenv("LOG_DIR", "/tmp/log-override")
	if got := GetLogsDir("zipcodes"); got != "/tmp/log-override" {
		t.Fatalf("log directory = %q, want documented LOG_DIR override", got)
	}
	t.Setenv("LOG_DIR", "")
	if got := GetLogsDir("zipcodes"); got == "/tmp/legacy-logs" {
		t.Fatalf("undocumented LOGS_DIR override was accepted: %q", got)
	}
}

func TestDatabaseDirectoryUsesDocumentedOverrideAndContainerDefault(t *testing.T) {
	t.Setenv("DATABASE_DIR", "/tmp/sqlite-override")
	if got := GetDatabaseDir("/home/test/data"); got != "/tmp/sqlite-override" {
		t.Fatalf("database directory override = %q", got)
	}
	t.Setenv("DATABASE_DIR", "")
	if got := defaultDatabaseDir("/data/zipcodes", true); got != "/data/db/sqlite" {
		t.Fatalf("container database directory = %q", got)
	}
	if got := defaultDatabaseDir("/home/test/data", false); got != filepath.Join("/home/test/data", "db") {
		t.Fatalf("native database directory = %q", got)
	}
}

func TestPIDFileDefaultsAndStaleDetection(t *testing.T) {
	if got := DefaultPIDFile("zipcodes", "/var/lib/apimgr/zipcodes", true); got != "/var/run/apimgr/zipcodes/zipcodes.pid" {
		t.Fatalf("system PID file = %q", got)
	}
	if got := DefaultPIDFile("zipcodes", "/home/test/.local/share/apimgr/zipcodes", false); got != "/home/test/.local/share/apimgr/zipcodes/zipcodes.pid" {
		t.Fatalf("user PID file = %q", got)
	}
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if running, pid, err := ExistingServerPIDReadOnly(path); err != nil || running || pid != 0 {
		t.Fatalf("read-only corrupt PID check = %t, %d, %v", running, pid, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "not-a-pid\n" {
		t.Fatalf("read-only PID check changed the file: data=%q error=%v", data, err)
	}
	if running, pid, err := checkPIDFile(path); err != nil || running || pid != 0 {
		t.Fatalf("missing PID file = %t, %d, %v", running, pid, err)
	}
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if running, pid, err := checkPIDFile(path); err != nil || running || pid != 0 {
		t.Fatalf("corrupt PID file = %t, %d, %v", running, pid, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt PID file was not removed: %v", err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if running, pid, err := checkPIDFile(path); err != nil || running || pid != 0 {
		t.Fatalf("stale PID file = %t, %d, %v", running, pid, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale PID file was not removed: %v", err)
	}
}

func TestPIDFileContainerBehavior(t *testing.T) {
	t.Setenv("container", "test")
	path := filepath.Join(t.TempDir(), "nested", "server.pid")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if running, pid, err := CheckPIDFile(path); err != nil || running || pid != 0 {
		t.Fatalf("container PID check = %t, %d, %v", running, pid, err)
	}
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "not-a-pid\n" {
		t.Fatalf("container PID check modified the file: %q, %v", contents, err)
	}
	newPath := filepath.Join(t.TempDir(), "nested", "new-server.pid")
	if err := WritePIDFile(newPath, false); err != nil {
		t.Fatalf("container PID write: %v", err)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("container wrote a PID file: %v", err)
	}
	if err := RemovePIDFile(newPath); err != nil {
		t.Fatalf("container PID cleanup: %v", err)
	}
}

func TestSystemServiceManagerTakesPrecedenceOverContainerMarker(t *testing.T) {
	t.Setenv("container", "incus")
	t.Setenv("INVOCATION_ID", "systemd-test")
	if IsContainer() {
		t.Fatal("systemd service context was classified as an application container")
	}
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("RC_SVCNAME", "zipcodes")
	if IsContainer() {
		t.Fatal("OpenRC service context was classified as an application container")
	}
}

func TestServiceManagerContextDoesNotChangePrivilegeMode(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("RC_SVCNAME", "")
	expected := IsSystemMode()
	t.Setenv("INVOCATION_ID", "systemd-test")
	if got := IsSystemMode(); got != expected {
		t.Fatalf("systemd service context changed privilege mode to %t, want %t", got, expected)
	}
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("RC_SVCNAME", "zipcodes")
	if got := IsSystemMode(); got != expected {
		t.Fatalf("OpenRC service context changed privilege mode to %t, want %t", got, expected)
	}
}
