//go:build windows

package update

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

type windowsServiceStarterFunc func(args ...string) error

func (start windowsServiceStarterFunc) Start(args ...string) error { return start(args...) }

func TestApplyWindowsServiceArgumentsRejectAttemptOverrides(t *testing.T) {
	previous, hadPrevious := os.LookupEnv(UpdateAttemptEnvironment)
	t.Cleanup(func() {
		if hadPrevious {
			_ = os.Setenv(UpdateAttemptEnvironment, previous)
		} else {
			_ = os.Unsetenv(UpdateAttemptEnvironment)
		}
	})
	if err := os.Setenv(UpdateAttemptEnvironment, "stale"); err != nil {
		t.Fatal(err)
	}
	if err := ApplyWindowsServiceArguments(nil); err != nil {
		t.Fatalf("clear attempt for ordinary service start: %v", err)
	}
	if _, exists := os.LookupEnv(UpdateAttemptEnvironment); exists {
		t.Fatal("ordinary service start retained a stale update attempt")
	}
	if err := ApplyWindowsServiceArguments([]string{"--zipcodes-update-attempt", "1.2.3"}); err == nil {
		t.Fatal("service argument overrode the protected pending-record marker")
	}
	if _, exists := os.LookupEnv(UpdateAttemptEnvironment); exists {
		t.Fatal("rejected service arguments left an update attempt in the environment")
	}
}

func TestMarkWindowsServerProcess(t *testing.T) {
	previous, hadPrevious := os.LookupEnv(windowsServerEnvironment)
	t.Cleanup(func() {
		if hadPrevious {
			_ = os.Setenv(windowsServerEnvironment, previous)
		} else {
			_ = os.Unsetenv(windowsServerEnvironment)
		}
	})
	if err := os.Unsetenv(windowsServerEnvironment); err != nil {
		t.Fatal(err)
	}
	if err := MarkWindowsServerProcess(); err != nil {
		t.Fatalf("mark server process: %v", err)
	}
	if got := os.Getenv(windowsServerEnvironment); got != "1" {
		t.Fatalf("server process marker = %q, want 1", got)
	}
}

func TestWindowsServiceMayReadPendingSystemUpdate(t *testing.T) {
	tests := []struct {
		name            string
		serverProcess   bool
		startedElevated bool
		fileOwner       string
		dirOwner        string
		want            bool
	}{
		{name: "service account reads administrator-owned install", serverProcess: true, fileOwner: "S-1-5-32-544", dirOwner: "S-1-5-18", want: true},
		{name: "ordinary process cannot use service read path", fileOwner: "S-1-5-32-544", dirOwner: "S-1-5-18"},
		{name: "elevated updater uses normal install classification", serverProcess: true, startedElevated: true, fileOwner: "S-1-5-32-544", dirOwner: "S-1-5-18"},
		{name: "unprotected executable owner rejected", serverProcess: true, fileOwner: "S-1-5-21-100", dirOwner: "S-1-5-18"},
		{name: "unprotected directory owner rejected", serverProcess: true, fileOwner: "S-1-5-32-544", dirOwner: "S-1-5-21-100"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := windowsServicePendingReadAllowed(test.serverProcess, test.startedElevated, test.fileOwner, test.dirOwner); got != test.want {
				t.Fatalf("pending read allowed = %t, want %t", got, test.want)
			}
		})
	}
}

func TestWindowsServicePendingReaderRequiresSCMMarker(t *testing.T) {
	previous, hadPrevious := os.LookupEnv(windowsServiceEnvironment)
	t.Cleanup(func() {
		if hadPrevious {
			_ = os.Setenv(windowsServiceEnvironment, previous)
		} else {
			_ = os.Unsetenv(windowsServiceEnvironment)
		}
	})
	if err := os.Unsetenv(windowsServiceEnvironment); err != nil {
		t.Fatal(err)
	}
	if windowsServicePendingReader(false) {
		t.Fatal("ordinary server process was classified as a Windows service")
	}
	if err := os.Setenv(windowsServiceEnvironment, "1"); err != nil {
		t.Fatal(err)
	}
	if !windowsServicePendingReader(false) {
		t.Fatal("SCM-marked non-elevated service was not allowed to read pending state")
	}
	if windowsServicePendingReader(true) {
		t.Fatal("elevated updater was classified as a read-only service")
	}
}

func TestWindowsServiceExecutablePathStripsArguments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zip codes.exe")
	if err := os.WriteFile(path, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"\"" + path + "\" --config C:\\ProgramData\\zipcodes\\config", path} {
		got, err := windowsServiceExecutablePath(command)
		if err != nil || !strings.EqualFold(got, abs) {
			t.Fatalf("service executable path for %q = %q, %v; want %q", command, got, err, abs)
		}
	}
	if _, err := windowsServiceExecutablePath("\"unclosed"); err == nil {
		t.Fatal("unmatched service executable quotes were accepted")
	}
}

func TestRestoreWindowsPendingSnapshotRestoresVerifiedOwnerAndMode(t *testing.T) {
	installer, rollback, current := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	want, err := os.ReadFile(rollback.binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("failed candidate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restoreWindowsPendingSnapshot(installer); err != nil {
		t.Fatalf("restore previous Windows executable: %v", err)
	}
	got, err := os.ReadFile(current)
	if err != nil || string(got) != string(want) {
		t.Fatalf("restored Windows executable = %q, %v; want %q", got, err, want)
	}
	metadata, err := readRollbackMetadata(rollback, installTarget{kind: userInstall, owner: rollback.owner, mode: rollback.mode})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(current)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := windowsOwner(current)
	if err != nil || owner != metadata.Owner || !sameWindowsMode(info.Mode(), os.FileMode(metadata.Mode)) {
		t.Fatalf("restored Windows metadata owner=%q mode=%v err=%v; want owner=%q mode=%v", owner, info.Mode().Perm(), err, metadata.Owner, os.FileMode(metadata.Mode).Perm())
	}
}

func TestWindowsHelperFailurePersistsForNextStartup(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "update"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(windowsDataDirEnvironment, "")
	t.Setenv(windowsConfigDirEnvironment, "")
	t.Setenv(windowsVersionEnvironment, "")
	if err := setWindowsUpdateFailureContext(dataDir, t.TempDir(), "2.0.0"); err != nil {
		t.Fatalf("set helper failure context: %v", err)
	}
	if err := persistWindowsHelperFailure(errors.New("service start failed")); err != nil {
		t.Fatalf("persist helper failure: %v", err)
	}
	record, found, err := (Installer{DataDir: dataDir}).PendingWindowsHelperFailure()
	if err != nil || !found || record.Version != "2.0.0" || record.FailureStage != "replacement" || record.Reason != "service start failed" {
		t.Fatalf("pending helper failure = %+v, found=%v, err=%v", record, found, err)
	}
}

func TestReplaceWindowsUnlockedPreservesOwnerAndRenamesOnlyAfterUnlock(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "zipcodes.exe")
	candidate := current + ".candidate"
	if err := os.WriteFile(current, []byte("old-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("new-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	owner, err := windowsOwner(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := replaceWindowsUnlocked(current, candidate); err != nil {
		t.Fatalf("replace unlocked executable: %v", err)
	}
	if got, err := os.ReadFile(current); err != nil || string(got) != "new-binary" {
		t.Fatalf("installed executable = %q, %v; want new-binary", got, err)
	}
	if got, err := os.ReadFile(current + ".old"); err != nil || string(got) != "old-binary" {
		t.Fatalf("saved executable = %q, %v; want old-binary", got, err)
	}
	if _, err := os.Lstat(candidate); !os.IsNotExist(err) {
		t.Fatalf("candidate still exists, error = %v", err)
	}
	if got, err := windowsOwner(current); err != nil || got != owner {
		t.Fatalf("installed owner = %q, %v; want %q", got, err, owner)
	}
}

func TestRemoveEnvironmentKeysIgnoresKeyCase(t *testing.T) {
	filtered := removeEnvironmentKeys([]string{"PATH=x", strings.ToLower(windowsHelperEnvironment) + "=1", strings.ToLower(windowsServerEnvironment) + "=1", "ZIPCODES_UPDATE_ATTEMPT=1.2.3"}, windowsHelperEnvironment, windowsServerEnvironment)
	if len(filtered) != 2 || filtered[0] != "PATH=x" || filtered[1] != "ZIPCODES_UPDATE_ATTEMPT=1.2.3" {
		t.Fatalf("filtered environment = %#v", filtered)
	}
}

func TestWindowsServiceLookupOnlyTreatsMissingServiceAsDirectMode(t *testing.T) {
	if !windowsServiceDoesNotExist(errors.Join(errors.New("open service"), windows.ERROR_SERVICE_DOES_NOT_EXIST)) {
		t.Fatal("missing service error was not recognized")
	}
	if windowsServiceDoesNotExist(errors.New("access denied")) {
		t.Fatal("service access error was treated as a missing service")
	}
}

func TestWindowsServiceStatesAreStoppedBeforeReplacement(t *testing.T) {
	for _, test := range []struct {
		state svc.State
		want  bool
	}{
		{state: svc.Stopped, want: false},
		{state: svc.StopPending, want: false},
		{state: svc.Running, want: true},
		{state: svc.StartPending, want: true},
		{state: svc.Paused, want: true},
		{state: svc.ContinuePending, want: true},
	} {
		if got := windowsServiceNeedsStop(test.state); got != test.want {
			t.Errorf("windowsServiceNeedsStop(%v) = %t, want %t", test.state, got, test.want)
		}
	}
}

func TestRestartWindowsServiceAfterFailureReturnsRestartError(t *testing.T) {
	want := errors.New("service restart failed")
	got := restartWindowsServiceAfterFailure(windowsServiceStarterFunc(func(...string) error { return want }), true, errors.New("replacement failed"))
	if !errors.Is(got, want) {
		t.Fatalf("restart failure was not retained: %v", got)
	}
}

func TestReplaceWindowsUnlockedPreservesReadOnlyMode(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "zipcodes.exe")
	candidate := current + ".candidate"
	if err := os.WriteFile(current, []byte("old-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("new-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(current, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(candidate, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := replaceWindowsUnlocked(current, candidate); err != nil {
		t.Fatalf("replace read-only executable: %v", err)
	}
	info, err := os.Stat(current)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("replacement retained writable mode: %v", info.Mode().Perm())
	}
}

func TestReplaceWindowsUnlockedRejectsModeMismatchBeforeSwapping(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "zipcodes.exe")
	candidate := current + ".candidate"
	if err := os.WriteFile(current, []byte("old-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("new-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(current, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := replaceWindowsUnlocked(current, candidate); err == nil {
		t.Fatal("replacement with a different read-only state succeeded")
	}
	if got, err := os.ReadFile(current); err != nil || string(got) != "old-binary" {
		t.Fatalf("installed executable after rejected replacement = %q, %v; want original", got, err)
	}
	if info, err := os.Stat(current); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("rejected replacement changed read-only state: %v", info.Mode().Perm())
	}
}

func TestCopyWindowsCandidatePreservesReadOnlyMode(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, "staged.exe")
	destination := filepath.Join(directory, "installed.exe.candidate")
	if err := os.WriteFile(source, []byte("staged-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(source, 0o400); err != nil {
		t.Fatal(err)
	}
	owner, err := windowsOwner(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyWindowsCandidate(source, destination, owner, os.FileMode(0o400)); err != nil {
		t.Fatalf("copy read-only candidate: %v", err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("copied candidate retained writable mode: %v", info.Mode().Perm())
	}
}
