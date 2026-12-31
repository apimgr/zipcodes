package app

import (
	"errors"
	"os"
	"testing"

	"github.com/apimgr/zipcodes/src/paths"
)

func TestRootMaintenancePrivilegeDropPolicy(t *testing.T) {
	for _, test := range []struct {
		name      string
		elevated  bool
		goos      string
		command   string
		arguments []string
		want      bool
	}{
		{name: "root data command", elevated: true, goos: "linux", command: "token", want: true},
		{name: "root update install stays elevated", elevated: true, goos: "linux", command: "update", arguments: []string{"yes"}, want: false},
		{name: "root default update install stays elevated", elevated: true, goos: "linux", command: "update", want: false},
		{name: "root maintenance update default install stays elevated", elevated: true, goos: "linux", command: "update", arguments: []string{""}, want: false},
		{name: "root maintenance update install stays elevated", elevated: true, goos: "linux", command: "update", arguments: []string{"yes", "--channel", "stable"}, want: false},
		{name: "root update check drops", elevated: true, goos: "linux", command: "update", arguments: []string{"check"}, want: true},
		{name: "root update branch drops", elevated: true, goos: "linux", command: "update", arguments: []string{"branch", "stable"}, want: true},
		{name: "root maintenance update help avoids privilege setup", elevated: true, goos: "linux", command: "update", arguments: []string{"help"}, want: false},
		{name: "user command", elevated: false, goos: "linux", command: "token", want: false},
		{name: "Windows service account", elevated: true, goos: "windows", command: "token", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rootMaintenanceNeedsPrivilegeDrop(test.elevated, test.goos, test.command, test.arguments...); got != test.want {
				t.Fatalf("rootMaintenanceNeedsPrivilegeDrop() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestMaintenanceDatabaseDirectoryUsesResolvedLocalStorage(t *testing.T) {
	dataDir := t.TempDir()
	for _, test := range []struct {
		name, databaseURL, driver, want string
	}{
		{name: "default sqlite", driver: "sqlite", want: paths.GetDatabaseDir(dataDir)},
		{name: "custom file URL", databaseURL: "file:///var/lib/custom/zipcodes.db", driver: "sqlite", want: "/var/lib/custom"},
		{name: "remote mirror", databaseURL: "libsql://db.example.test", driver: "libsql", want: paths.GetDatabaseDir(dataDir)},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := maintenanceDatabaseDirectory(test.databaseURL, test.driver, dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("maintenanceDatabaseDirectory() = %q, want %q", got, test.want)
			}
		})
	}
	if _, err := maintenanceDatabaseDirectory("postgres://db.example.test/zipcodes", "sqlite", dataDir); err == nil {
		t.Fatal("unsupported database URL was accepted")
	}
}

func TestBackupDirectoryOwnershipFailureDoesNotStopStartupRepair(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("backup ownership failure simulation requires root")
	}
	backupDir := t.TempDir()
	oldChown := startupChown
	startupChown = func(*os.File, int, int) error { return errors.New("root-squashed filesystem") }
	t.Cleanup(func() { startupChown = oldChown })
	if err := repairStartupPaths([]startupRepairPath{{path: backupDir, backupOnly: true}}, os.Getuid()+1, os.Getgid(), true); err != nil {
		t.Fatalf("backup ownership failure stopped startup repair: %v", err)
	}
	info, err := os.Stat(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("backup directory mode = %04o, want 0755", info.Mode().Perm())
	}
}
