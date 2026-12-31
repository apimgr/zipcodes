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

func mustStagingPath(t *testing.T, installer Installer, name string) string {
	t.Helper()
	path, err := installer.stagingPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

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
	hintPath, err := installer.pendingHintPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hintPath); err != nil {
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
	marker := mustStagingPath(t, installer, "2.0.0.attempt")
	consumedMarker := mustStagingPath(t, installer, "2.0.0.attempt.consumed")
	markerData, err := os.ReadFile(marker)
	if err != nil || string(markerData) != "2.0.0\n" {
		t.Fatalf("service-owned attempt marker = %q, %v", markerData, err)
	}
	updateDir := mustStagingPath(t, installer, "")
	directoryOwner, err := ownerOfPath(updateDir)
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
	if err := os.Rename(mustStagingPath(t, installer, "2.0.0.attempt"), mustStagingPath(t, installer, "2.0.0.attempt.consumed")); err != nil {
		t.Fatalf("consume attempt marker for cleanup test: %v", err)
	}
	if err := installer.clearPendingUpdate(files, "2.0.0", false); err != nil {
		t.Fatalf("clear pending update: %v", err)
	}
	for _, path := range []string{mustStagingPath(t, installer, "2.0.0.attempt"), mustStagingPath(t, installer, "2.0.0.attempt.consumed")} {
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

func TestWindowsRollbackNoticeIsDurableUntilAcknowledged(t *testing.T) {
	installer := Installer{DataDir: t.TempDir(), CurrentVersion: "1.0.0"}
	if err := os.MkdirAll(filepath.Join(installer.DataDir, "update"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := WindowsRollbackNotice{
		PreviousVersion: "1.0.0", AttemptedVersion: "2.0.0",
		FailureStage: "readiness_timeout", Reason: "updated Windows service did not reach readiness",
	}
	if err := installer.WriteWindowsRollbackNotice(want); err != nil {
		t.Fatalf("write rollback notice: %v", err)
	}
	records, err := installer.PendingWindowsRollbackNotices()
	if err != nil || len(records) != 1 || records[0] != want {
		t.Fatalf("pending rollback notices = %+v, %v; want %+v", records, err, want)
	}
	if err := installer.AcknowledgeWindowsRollbackNotice(want.AttemptedVersion); err != nil {
		t.Fatalf("acknowledge rollback notice: %v", err)
	}
	records, err = installer.PendingWindowsRollbackNotices()
	if err != nil || len(records) != 0 {
		t.Fatalf("rollback notices after acknowledgement = %+v, %v", records, err)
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
	installedEventPath, err := installer.installedEventPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(installedEventPath); err != nil {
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

func TestUpdateStagingDirectoryUsesSymlinkTarget(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	dataDir := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(dataDir, "update")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: dataDir}
	wantOwner, err := ownerOfPath(outside)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := installer.ensureUpdateDirectory(true)
	if err != nil || owner != wantOwner {
		t.Fatalf("update staging symlink target owner = (%q, %v)", owner, err)
	}
	updateDir := mustStagingPath(t, installer, "")
	if updateDir != outside {
		t.Fatalf("update staging directory = %q, want resolved target %q", updateDir, outside)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("update staging link was replaced: info=%v err=%v", info, err)
	}
	if err := os.WriteFile(filepath.Join(updateDir, "staged"), []byte("candidate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "staged")); err != nil {
		t.Fatalf("staged file was not written at target: %v", err)
	}
}

func TestUpdatePathHelpersReturnSymlinkResolutionErrors(t *testing.T) {
	root := t.TempDir()
	loop := filepath.Join(root, "data-loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	installer := Installer{DataDir: loop}
	if _, err := installer.directory(); err == nil {
		t.Fatal("update directory helper accepted a data-directory symlink loop")
	}
	if _, err := installer.pendingHintPath(); err == nil {
		t.Fatal("pending hint helper accepted a data-directory symlink loop")
	}
	if err := installer.rejectStageWhilePending(); err == nil {
		t.Fatal("staging preflight accepted a data-directory symlink loop")
	}
}

func TestUpdateFilePathHelpersResolveOperatorSymlinks(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: dataDir}
	if _, err := installer.ensureUpdateDirectory(true); err != nil {
		t.Fatal(err)
	}
	hintTarget := filepath.Join(outside, "pending")
	if err := os.Symlink(hintTarget, filepath.Join(dataDir, "update-pending")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	hintPath, err := installer.pendingHintPath()
	if err != nil || hintPath != hintTarget {
		t.Fatalf("pending hint path = %q, %v; want resolved %q", hintPath, err, hintTarget)
	}
	markerTarget := filepath.Join(outside, "marker")
	updateDir := mustStagingPath(t, installer, "")
	if err := os.Symlink(markerTarget, filepath.Join(updateDir, "2.0.0.ready")); err != nil {
		t.Fatalf("create readiness marker link: %v", err)
	}
	markerPath, err := installer.stagingPath("2.0.0.ready")
	if err != nil || markerPath != filepath.Join(updateDir, "2.0.0.ready") {
		t.Fatalf("staging marker path = %q, %v; want link path %q", markerPath, err, filepath.Join(updateDir, "2.0.0.ready"))
	}
}

func TestResolvedUpdateDirectoryRemainsStableAfterSymlinkRetarget(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	firstTarget := filepath.Join(root, "first-update")
	secondTarget := filepath.Join(root, "second-update")
	if err := os.MkdirAll(firstTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secondTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dataDir, "update")
	if err := os.Symlink(firstTarget, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	installer, err := (Installer{DataDir: dataDir}).ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, link); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.FirstNotice("2.0.0"); err != nil {
		t.Fatalf("record update notice at resolved path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(firstTarget, "notified-version")); err != nil {
		t.Fatalf("resolved target did not receive update notice: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secondTarget, "notified-version")); !os.IsNotExist(err) {
		t.Fatalf("retargeted path unexpectedly received update notice: stat error = %v", err)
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
