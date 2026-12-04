package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func preparePendingUpdateForTest(t *testing.T) (Installer, *rollbackFiles, string) {
	t.Helper()
	installDir := t.TempDir()
	configDir := t.TempDir()
	dataDir := t.TempDir()
	current := filepath.Join(installDir, "zipcodes")
	if err := os.WriteFile(current, []byte("previous binary"), 0o750); err != nil {
		t.Fatal(err)
	}
	installer := Installer{
		DataDir: dataDir, ConfigDir: configDir, currentBinaryPathOverride: current,
		CurrentVersion: "1.0.0",
	}
	if _, err := installer.ensureUpdateDirectory(true); err != nil {
		t.Fatal(err)
	}
	rollback, err := installer.prepareRollback(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := rollback.promote(); err != nil {
		t.Fatal(err)
	}
	if err := rollback.finish(); err != nil {
		t.Fatal(err)
	}
	if err := installer.writePendingUpdate(rollback, current, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	return installer, rollback, current
}

func TestPendingUpdateCandidateNeedsMatchingAttempt(t *testing.T) {
	installer, _, _ := preparePendingUpdateForTest(t)
	if err := os.Remove(installer.pendingHintPath()); err != nil {
		t.Fatal(err)
	}
	if pending, err := installer.PendingStateExists(); err != nil || !pending {
		t.Fatalf("protected pending state without its hint = %v, %v", pending, err)
	}
	installer.CurrentVersion = "2.0.0"
	result, err := installer.RecoverPendingUpdate("2.0.0")
	if err != nil || !result.CandidateActive {
		t.Fatalf("matching candidate recovery = %+v, %v", result, err)
	}
	if err := installer.Stage(t.Context(), Release{Tag: "3.0.0"}); err == nil {
		t.Fatal("staging accepted while an update was pending")
	}
}

func TestPendingAttemptFileIsConsumedExactlyOnce(t *testing.T) {
	installer, _, _ := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	if err := installer.SetPendingAttempt("2.0.0"); err != nil {
		t.Fatalf("set update attempt file: %v", err)
	}
	current, files, target, err := installer.pendingPaths()
	if err != nil {
		t.Fatal(err)
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		t.Fatal(err)
	}
	if record.InstallPath != current || record.Attempt != "2.0.0" {
		t.Fatalf("initial Windows pending marker = %+v", record)
	}
	data, err := os.ReadFile(files.pending)
	if err != nil || strings.Contains(string(data), `"attempt_consumed"`) {
		t.Fatalf("pending record contains obsolete consumption state: %s, %v", data, err)
	}
	marker := installer.attemptMarkerPath("2.0.0")
	consumedMarker := installer.consumedAttemptMarkerPath("2.0.0")
	markerData, err := os.ReadFile(marker)
	if err != nil || string(markerData) != "2.0.0\n" {
		t.Fatalf("service-owned attempt marker = %q, %v", markerData, err)
	}
	directoryOwner, err := ownerOfPath(installer.directory())
	if err != nil || verifyOwnedPrivateFile(marker, directoryOwner) != nil {
		t.Fatalf("attempt marker owner/mode validation failed: %v", err)
	}
	consumed, err := installer.ConsumePendingAttempt()
	if err != nil || !consumed {
		t.Fatalf("consume update attempt = %v, %v", consumed, err)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("attempt marker remains after consumption: %v", err)
	}
	markerData, err = os.ReadFile(consumedMarker)
	if err != nil || string(markerData) != "2.0.0\n" {
		t.Fatalf("consumed attempt marker = %q, %v", markerData, err)
	}
	consumed, err = installer.ConsumePendingAttempt()
	if err != nil || consumed {
		t.Fatalf("replay update attempt = %v, %v", consumed, err)
	}
}

func TestWaitForUpdateReadyUsesMatchingPrivateMarker(t *testing.T) {
	installer, _, _ := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	if err := os.Setenv(UpdateAttemptEnvironment, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(UpdateAttemptEnvironment) })
	if err := installer.MarkUpdateReady("2.0.0"); err != nil {
		t.Fatalf("mark update ready: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := installer.WaitForUpdateReady(ctx, "2.0.0", time.Millisecond); err != nil {
		t.Fatalf("wait for ready update: %v", err)
	}
	if err := installer.WaitForUpdateReady(ctx, "3.0.0", time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait for mismatched version = %v, want deadline exceeded", err)
	}
}

func TestConsumedAttemptCanMarkReadyWithoutEnvironmentMarker(t *testing.T) {
	installer, _, _ := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	if err := installer.SetPendingAttempt("2.0.0"); err != nil {
		t.Fatalf("set update attempt file: %v", err)
	}
	oldAttempt, hadAttempt := os.LookupEnv(UpdateAttemptEnvironment)
	t.Cleanup(func() {
		if hadAttempt {
			_ = os.Setenv(UpdateAttemptEnvironment, oldAttempt)
		} else {
			_ = os.Unsetenv(UpdateAttemptEnvironment)
		}
	})
	if err := os.Unsetenv(UpdateAttemptEnvironment); err != nil {
		t.Fatal(err)
	}
	if err := installer.MarkUpdateReadyFromConsumedAttempt("2.0.0"); err == nil {
		t.Fatal("unconsumed attempt was allowed to mark the candidate ready")
	}
	consumed, err := installer.ConsumePendingAttempt()
	if err != nil || !consumed {
		t.Fatalf("consume update attempt = %v, %v", consumed, err)
	}
	if err := installer.MarkUpdateReadyFromConsumedAttempt("2.0.0"); err != nil {
		t.Fatalf("mark consumed attempt ready: %v", err)
	}
	ready, err := installer.updateReady("2.0.0")
	if err != nil || !ready {
		t.Fatalf("consumed attempt readiness = %v, %v", ready, err)
	}
}

func TestPendingUpdateCleanupRemovesWindowsAttemptMarkers(t *testing.T) {
	installer, files, _ := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	if err := installer.SetWindowsPendingAttempt("2.0.0"); err != nil {
		t.Fatalf("set Windows attempt file: %v", err)
	}
	if err := os.Rename(installer.attemptMarkerPath("2.0.0"), installer.consumedAttemptMarkerPath("2.0.0")); err != nil {
		t.Fatalf("consume attempt marker for cleanup test: %v", err)
	}
	if err := installer.clearPendingUpdate(files, "2.0.0", false); err != nil {
		t.Fatalf("clear pending update: %v", err)
	}
	for _, path := range []string{installer.attemptMarkerPath("2.0.0"), installer.consumedAttemptMarkerPath("2.0.0")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("attempt marker remains at %q: %v", path, err)
		}
	}
}

func TestWindowsHelperFailureMarkerIsDurableUntilAcknowledged(t *testing.T) {
	installer, _, _ := preparePendingUpdateForTest(t)
	record := WindowsHelperFailure{Version: "2.0.0", FailureStage: "replacement", Reason: "service start failed"}
	if err := installer.WriteWindowsHelperFailure(record); err != nil {
		t.Fatalf("write helper failure marker: %v", err)
	}
	got, found, err := installer.PendingWindowsHelperFailure()
	if err != nil || !found || got != record {
		t.Fatalf("pending helper failure = %+v, found=%v, err=%v", got, found, err)
	}
	if err := installer.AcknowledgeWindowsHelperFailure(); err != nil {
		t.Fatalf("acknowledge helper failure: %v", err)
	}
	if _, found, err := installer.PendingWindowsHelperFailure(); err != nil || found {
		t.Fatalf("helper failure remained after acknowledgement: found=%v, err=%v", found, err)
	}
}

func TestPendingUpdateReadinessFinalizesAndRecordsInstalledEvent(t *testing.T) {
	installer, rollback, _ := preparePendingUpdateForTest(t)
	installer.CurrentVersion = "2.0.0"
	previousAttempt := os.Getenv(UpdateAttemptEnvironment)
	if err := os.Setenv(UpdateAttemptEnvironment, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if previousAttempt == "" {
			_ = os.Unsetenv(UpdateAttemptEnvironment)
		} else {
			_ = os.Setenv(UpdateAttemptEnvironment, previousAttempt)
		}
	})
	if err := installer.MarkUpdateReady("2.0.0"); err != nil {
		t.Fatal(err)
	}
	result, err := installer.RecoverPendingUpdate("")
	if err != nil || !result.Finalized {
		t.Fatalf("readiness recovery = %+v, %v", result, err)
	}
	if _, err := os.Stat(rollback.binary); !os.IsNotExist(err) {
		t.Fatalf("finalized rollback binary remains: %v", err)
	}
	if _, err := os.Stat(installer.installedEventPath()); err != nil {
		t.Fatalf("installed event marker missing: %v", err)
	}
	if pending, err := installer.PendingHintExists(); err != nil || pending {
		t.Fatalf("pending hint after finalize = %v, %v", pending, err)
	}
}

func TestPendingUpdateWithoutReadinessRestoresPreviousBinary(t *testing.T) {
	installer, rollback, current := preparePendingUpdateForTest(t)
	if err := os.WriteFile(current, []byte("candidate binary"), 0o750); err != nil {
		t.Fatal(err)
	}
	installer.CurrentVersion = "2.0.0"
	result, err := installer.RecoverPendingUpdate("")
	if err != nil || !result.RollbackRestart {
		t.Fatalf("candidate rollback = %+v, %v", result, err)
	}
	data, err := os.ReadFile(current)
	if err != nil || string(data) != "previous binary" {
		t.Fatalf("restored binary = %q, %v", data, err)
	}
	installer.CurrentVersion = "1.0.0"
	result, err = installer.RecoverPendingUpdate("")
	if err != nil || !result.RollbackComplete {
		t.Fatalf("rollback completion = %+v, %v", result, err)
	}
	event, found, err := installer.PendingRollbackEvent()
	if err != nil || !found || event.PreviousVersion != "1.0.0" || event.AttemptedVersion != "2.0.0" || event.FailureStage == "" || event.Reason == "" {
		t.Fatalf("rollback event = %+v, found=%v, err=%v", event, found, err)
	}
	if _, err := os.Stat(rollback.binary); !os.IsNotExist(err) {
		t.Fatalf("completed rollback backup remains: %v", err)
	}
}

func TestUpdateStagingDirectoryRejectsSymlinks(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	dataDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dataDir, "update")); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: dataDir}
	if _, err := installer.ensureUpdateDirectory(true); err == nil {
		t.Fatal("update staging symlink was accepted")
	}
}

func TestOpenOwnedStagingFileRejectsSymlink(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, []byte("untrusted staged content"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "zipcodes.new")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	owner, err := ownerOfPath(directory)
	if err != nil {
		t.Fatal(err)
	}
	if file, err := openOwnedStagingFile(link, owner); err == nil {
		_ = file.Close()
		t.Fatal("staged binary symlink was accepted")
	}
}
