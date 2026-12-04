package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const UpdateAttemptEnvironment = "ZIPCODES_UPDATE_ATTEMPT"

type PendingUpdateResult struct {
	CandidateActive  bool
	RollbackRestart  bool
	RollbackComplete bool
	Finalized        bool
	PreviousVersion  string
	AttemptedVersion string
	FailureStage     string
	Reason           string
}

type pendingUpdateRecord struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
	Attempt          string `json:"attempt,omitempty"`
	Phase            string `json:"phase,omitempty"`
	FailureStage     string `json:"failure_stage,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type rollbackRecoveryRecord struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	FailureStage     string `json:"failure_stage"`
	Reason           string `json:"reason"`
}

type WindowsHelperFailure struct {
	Version      string `json:"version"`
	FailureStage string `json:"failure_stage"`
	Reason       string `json:"reason"`
}

func (i Installer) pendingHintPath() string {
	return filepath.Join(i.DataDir, "update-pending")
}

func (i Installer) ensureUpdateDirectory(create bool) (string, error) {
	if err := os.MkdirAll(i.DataDir, 0o700); err != nil {
		return "", fmt.Errorf("prepare update data directory: %w", err)
	}
	dataInfo, err := os.Lstat(i.DataDir)
	if err != nil || !dataInfo.IsDir() || dataInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("update data path is not a real directory")
	}
	dataOwner, err := ownerOfPath(i.DataDir)
	if err != nil {
		return "", fmt.Errorf("inspect update data directory owner: %w", err)
	}
	directory := i.directory()
	if create {
		if err := os.Mkdir(directory, 0o700); err != nil && !os.IsExist(err) {
			return "", fmt.Errorf("create update staging directory: %w", err)
		}
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return "", fmt.Errorf("inspect update staging directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !stagingDirectoryModeIsPrivate(info) {
		return "", errors.New("update staging directory is not private and real")
	}
	owner, err := ownerOfPath(directory)
	if err != nil || owner != dataOwner {
		return "", errors.New("update staging directory has an unexpected owner")
	}
	return dataOwner, nil
}

func (i Installer) PendingHintExists() (bool, error) {
	_, err := os.Lstat(i.pendingHintPath())
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect pending update hint: %w", err)
}

func (i Installer) PendingStateExists() (bool, error) {
	if pending, err := i.PendingHintExists(); err != nil || pending {
		return pending, err
	}
	current, err := i.currentBinaryPath()
	if err != nil {
		return false, nil
	}
	target, err := classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	if err != nil {
		return false, nil
	}
	files, err := rollbackLocation(target, current)
	if err != nil {
		return false, nil
	}
	_, err = os.Lstat(files.pending)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect protected pending update state: %w", err)
}

func (i Installer) rejectStageWhilePending() error {
	if _, err := os.Lstat(i.pendingHintPath()); err == nil {
		return errors.New("an update is already pending readiness")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect pending update state: %w", err)
	}
	if !i.StartedElevated && strings.TrimSpace(i.ConfigDir) == "" {
		return nil
	}
	current, err := i.currentBinaryPath()
	if err != nil {
		return err
	}
	target, err := classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	if err != nil {
		return err
	}
	files, err := rollbackLocation(target, current)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(files.pending); err == nil {
		return errors.New("an update is already pending readiness")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect protected pending update: %w", err)
	}
	return nil
}

func (i Installer) writePendingUpdate(files *rollbackFiles, current, attemptedVersion string) error {
	if !validUpdateVersion(i.CurrentVersion) || !validUpdateVersion(attemptedVersion) || filepath.Clean(current) != current {
		return errors.New("pending update metadata is invalid")
	}
	data, err := json.Marshal(pendingUpdateRecord{
		PreviousVersion:  i.CurrentVersion,
		AttemptedVersion: attemptedVersion,
		InstallPath:      current,
	})
	if err != nil {
		return fmt.Errorf("encode pending update metadata: %w", err)
	}
	if err := writePrivate(i.pendingHintPath(), []byte(attemptedVersion+"\n")); err != nil {
		return fmt.Errorf("write pending update hint: %w", err)
	}
	if err := writePrivate(files.pending, append(data, '\n')); err != nil {
		_ = os.Remove(i.pendingHintPath())
		return fmt.Errorf("write protected pending update metadata: %w", err)
	}
	return nil
}

func (i Installer) PendingAttemptVersion() (string, error) {
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return "", err
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		return "", err
	}
	if filepath.Clean(record.InstallPath) != current {
		return "", errors.New("pending update metadata names a different installation")
	}
	return record.AttemptedVersion, nil
}

func (i Installer) pendingPaths() (string, *rollbackFiles, installTarget, error) {
	current, err := i.currentBinaryPath()
	if err != nil {
		return "", nil, installTarget{}, err
	}
	target, err := classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	if err != nil {
		return "", nil, installTarget{}, err
	}
	files, err := rollbackLocation(target, current)
	if err != nil {
		return "", nil, installTarget{}, err
	}
	return current, files, target, nil
}

func readPendingUpdate(path, owner string, files *rollbackFiles) (pendingUpdateRecord, error) {
	var record pendingUpdateRecord
	if err := verifyOwnedPrivateFile(path, owner); err != nil {
		return record, fmt.Errorf("validate protected pending update metadata: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return record, fmt.Errorf("read protected pending update metadata: %w", err)
	}
	if len(data) > 4096 {
		return record, errors.New("pending update metadata exceeds the size limit")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return record, fmt.Errorf("decode pending update metadata: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return record, errors.New("pending update metadata contains trailing data")
	}
	if !validUpdateVersion(record.PreviousVersion) || !validUpdateVersion(record.AttemptedVersion) || record.PreviousVersion == record.AttemptedVersion || filepath.Clean(record.InstallPath) != record.InstallPath || !filepath.IsAbs(record.InstallPath) || record.InstallPath == "" || files == nil || (record.Attempt != "" && (!validUpdateVersion(record.Attempt) || record.Attempt != record.AttemptedVersion)) {
		return record, errors.New("pending update metadata does not match this installation")
	}
	return record, nil
}

func (i Installer) SetPendingAttempt(attempt string) error {
	if !validUpdateVersion(attempt) || attempt != i.CurrentVersion {
		return errors.New("update attempt does not match the pending version")
	}
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return err
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		return err
	}
	if record.AttemptedVersion != attempt || filepath.Clean(record.InstallPath) != current {
		return errors.New("update attempt does not match protected pending metadata")
	}
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return fmt.Errorf("validate update attempt directory: %w", err)
	}
	marker := i.attemptMarkerPath(attempt)
	consumedMarker := i.consumedAttemptMarkerPath(attempt)
	for _, path := range []string{marker, consumedMarker} {
		if err := removeOwnedAttemptMarker(path, directoryOwner); err != nil {
			return err
		}
	}
	if err := writePrivate(marker, []byte(attempt+"\n")); err != nil {
		return fmt.Errorf("write service-owned update attempt marker: %w", err)
	}
	if err := setFileOwnerToDirectoryOwner(marker, i.directory()); err != nil {
		_ = os.Remove(marker)
		return fmt.Errorf("make update attempt marker service-owned: %w", err)
	}
	record.Attempt = attempt
	if err := writePendingUpdateRecord(files.pending, record); err != nil {
		_ = os.Remove(marker)
		return err
	}
	return nil
}

func (i Installer) SetWindowsPendingAttempt(attempt string) error {
	return i.SetPendingAttempt(attempt)
}

func (i Installer) ConsumePendingAttempt() (bool, error) {
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return false, err
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		return false, err
	}
	if filepath.Clean(record.InstallPath) != current || record.Attempt != i.CurrentVersion {
		return false, nil
	}
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return false, fmt.Errorf("validate update attempt directory: %w", err)
	}
	marker := i.attemptMarkerPath(record.AttemptedVersion)
	consumedMarker := i.consumedAttemptMarkerPath(record.AttemptedVersion)
	if _, err := os.Lstat(consumedMarker); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("inspect consumed update attempt marker: %w", err)
	}
	if err := verifyOwnedPrivateFile(marker, directoryOwner); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("validate update attempt marker: %w", err)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return false, fmt.Errorf("read update attempt marker: %w", err)
	}
	if string(data) != record.AttemptedVersion+"\n" {
		return false, errors.New("update attempt marker does not match pending metadata")
	}
	if err := os.Rename(marker, consumedMarker); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("atomically consume update attempt marker: %w", err)
	}
	if err := syncDirectory(i.directory()); err != nil {
		return false, fmt.Errorf("sync consumed update attempt marker: %w", err)
	}
	return true, nil
}

func (i Installer) ConsumeWindowsPendingAttempt() (bool, error) {
	return i.ConsumePendingAttempt()
}

func (i Installer) attemptMarkerPath(version string) string {
	return filepath.Join(i.directory(), version+".attempt")
}

func (i Installer) consumedAttemptMarkerPath(version string) string {
	return i.attemptMarkerPath(version) + ".consumed"
}

func removeOwnedAttemptMarker(path, owner string) error {
	if err := verifyOwnedPrivateFile(path, owner); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("validate stale Windows update attempt marker: %w", err)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale Windows update attempt marker: %w", err)
	}
	return nil
}

func writePendingUpdateRecord(path string, record pendingUpdateRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode pending update metadata: %w", err)
	}
	return writePrivate(path, append(data, '\n'))
}

func (i Installer) RecoverPendingUpdate(attempt string) (PendingUpdateResult, error) {
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return PendingUpdateResult{}, err
	}
	if _, err := os.Lstat(files.pending); os.IsNotExist(err) {
		if _, hintErr := os.Lstat(i.pendingHintPath()); hintErr == nil {
			return PendingUpdateResult{}, errors.New("pending update hint has no protected record")
		} else if !os.IsNotExist(hintErr) {
			return PendingUpdateResult{}, fmt.Errorf("inspect pending update hint: %w", hintErr)
		}
		return PendingUpdateResult{}, nil
	} else if err != nil {
		return PendingUpdateResult{}, fmt.Errorf("inspect protected pending update metadata: %w", err)
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		return PendingUpdateResult{}, err
	}
	if filepath.Clean(record.InstallPath) != current {
		return PendingUpdateResult{}, errors.New("pending update metadata names a different installation")
	}
	result := PendingUpdateResult{PreviousVersion: record.PreviousVersion, AttemptedVersion: record.AttemptedVersion, FailureStage: record.FailureStage, Reason: record.Reason}
	if record.Phase == "" && i.CurrentVersion == record.AttemptedVersion && attempt == record.AttemptedVersion {
		result.CandidateActive = true
		return result, nil
	}
	if record.Phase == "rollback_in_progress" && i.CurrentVersion == record.PreviousVersion {
		if err := i.completeRollback(files, record); err != nil {
			return result, err
		}
		result.RollbackComplete = true
		return result, nil
	}
	if i.CurrentVersion == record.PreviousVersion {
		if err := i.clearPendingUpdate(files, record.AttemptedVersion, false); err != nil {
			return result, err
		}
		return result, nil
	}
	if i.CurrentVersion != record.AttemptedVersion {
		return result, errors.New("running version does not match pending update metadata")
	}
	ready, err := i.updateReady(record.AttemptedVersion)
	if err != nil {
		return result, err
	}
	if ready {
		if err := i.writeInstalledEventVersion(record.PreviousVersion, record.AttemptedVersion); err != nil {
			return result, fmt.Errorf("persist installed-update event: %w", err)
		}
		if err := i.clearPendingUpdate(files, record.AttemptedVersion, true); err != nil {
			return result, err
		}
		result.Finalized = true
		return result, nil
	}
	record.Phase = "rollback_in_progress"
	record.FailureStage = "startup_readiness"
	record.Reason = "candidate exited before readiness was recorded"
	data, err := json.Marshal(record)
	if err != nil {
		return result, fmt.Errorf("encode rollback state: %w", err)
	}
	if err := writePrivate(files.pending, append(data, '\n')); err != nil {
		return result, fmt.Errorf("persist rollback state: %w", err)
	}
	if err := restoreRollbackFile(current, files, target); err != nil {
		return result, fmt.Errorf("restore previous executable: %w", err)
	}
	result.RollbackRestart = true
	result.FailureStage = record.FailureStage
	result.Reason = record.Reason
	return result, nil
}

func (i Installer) MarkUpdateReady(version string) error {
	if version == "" || version != i.CurrentVersion || os.Getenv(UpdateAttemptEnvironment) != version {
		return errors.New("update readiness does not match the active attempt")
	}
	return i.writeUpdateReady(version)
}

func (i Installer) MarkUpdateReadyFromConsumedAttempt(version string) error {
	if version == "" || version != i.CurrentVersion {
		return errors.New("update readiness does not match the consumed attempt")
	}
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return err
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if err != nil {
		return err
	}
	if record.Attempt != version || record.AttemptedVersion != version || filepath.Clean(record.InstallPath) != current {
		return errors.New("consumed update attempt does not match protected pending metadata")
	}
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return fmt.Errorf("validate consumed update attempt directory: %w", err)
	}
	marker := i.consumedAttemptMarkerPath(version)
	if err := verifyOwnedPrivateFile(marker, directoryOwner); err != nil {
		return fmt.Errorf("validate consumed update attempt marker: %w", err)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return fmt.Errorf("read consumed update attempt marker: %w", err)
	}
	if string(data) != version+"\n" {
		return errors.New("consumed update attempt marker does not match protected metadata")
	}
	return i.writeUpdateReady(version)
}

func (i Installer) writeUpdateReady(version string) error {
	if !validUpdateVersion(version) {
		return errors.New("update readiness version is invalid")
	}
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return fmt.Errorf("validate update readiness directory: %w", err)
	}
	return writePrivate(i.readyMarkerPath(version), []byte(version+"\n"))
}

func (i Installer) readyMarkerPath(version string) string {
	return filepath.Join(i.directory(), version+".ready")
}

func (i Installer) updateReady(version string) (bool, error) {
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return false, err
	}
	path := i.readyMarkerPath(version)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect update readiness marker: %w", err)
	}
	if !info.Mode().IsRegular() || !stagingFileModeIsPrivate(info) {
		return false, errors.New("update readiness marker is not a private regular file")
	}
	if err := verifyOwnedPrivateFile(path, directoryOwner); err != nil {
		return false, fmt.Errorf("validate update readiness marker: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read update readiness marker: %w", err)
	}
	return string(data) == version+"\n", nil
}

func (i Installer) WaitForUpdateReady(ctx context.Context, version string, interval time.Duration) error {
	if !validUpdateVersion(version) {
		return errors.New("update readiness version is invalid")
	}
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		ready, err := i.updateReady(version)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (i Installer) clearPendingUpdate(files *rollbackFiles, version string, finalized bool) error {
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return fmt.Errorf("validate update staging directory before cleanup: %w", err)
	}
	if finalized {
		if err := os.Remove(files.binary); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove finalized rollback binary: %w", err)
		}
		if err := os.Remove(files.metadata); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove finalized rollback metadata: %w", err)
		}
	} else {
		if err := os.Remove(files.binary); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove unused rollback binary: %w", err)
		}
		if err := os.Remove(files.metadata); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove unused rollback metadata: %w", err)
		}
	}
	if err := os.Remove(files.pending); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove pending update metadata: %w", err)
	}
	if err := os.Remove(i.pendingHintPath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove pending update hint: %w", err)
	}
	if err := os.Remove(i.readyMarkerPath(version)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove update readiness marker: %w", err)
	}
	if err := os.Remove(i.attemptMarkerPath(version)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove Windows update attempt marker: %w", err)
	}
	if err := os.Remove(i.consumedAttemptMarkerPath(version)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove consumed Windows update attempt marker: %w", err)
	}
	if err := syncDirectory(files.dir); err != nil {
		return fmt.Errorf("sync update installation directory: %w", err)
	}
	if err := syncDirectory(i.directory()); err != nil {
		return fmt.Errorf("sync update staging directory: %w", err)
	}
	return syncDirectory(i.DataDir)
}

func (i Installer) rollbackRecoveryEventPath() string {
	return filepath.Join(i.DataDir, "update-rollback-event.json")
}

func (i Installer) windowsHelperFailurePath() string {
	return filepath.Join(i.directory(), "windows-helper-failure.json")
}

func (i Installer) WriteWindowsHelperFailure(record WindowsHelperFailure) error {
	if !validUpdateVersion(record.Version) || record.FailureStage == "" || record.Reason == "" || len(record.Reason) > 2048 {
		return errors.New("windows helper failure record is invalid")
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode Windows helper failure: %w", err)
	}
	path := i.windowsHelperFailurePath()
	if err := writePrivate(path, append(data, '\n')); err != nil {
		return fmt.Errorf("persist Windows helper failure: %w", err)
	}
	if err := setFileOwner(path, owner); err != nil {
		return fmt.Errorf("set Windows helper failure owner: %w", err)
	}
	return nil
}

func (i Installer) PendingWindowsHelperFailure() (WindowsHelperFailure, bool, error) {
	var record WindowsHelperFailure
	path := i.windowsHelperFailurePath()
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return record, false, nil
	} else if err != nil {
		return record, false, fmt.Errorf("inspect Windows helper failure: %w", err)
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return record, false, err
	}
	if err := verifyOwnedPrivateFile(path, owner); err != nil {
		return record, false, fmt.Errorf("validate Windows helper failure: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return record, false, fmt.Errorf("read Windows helper failure: %w", err)
	}
	if len(data) > 4096 || json.Unmarshal(data, &record) != nil || !validUpdateVersion(record.Version) || record.FailureStage == "" || record.Reason == "" || len(record.Reason) > 2048 {
		return WindowsHelperFailure{}, false, errors.New("windows helper failure record is invalid")
	}
	return record, true, nil
}

func (i Installer) AcknowledgeWindowsHelperFailure() error {
	err := os.Remove(i.windowsHelperFailurePath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (i Installer) writeRollbackRecoveryEvent(record rollbackRecoveryRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode rollback event: %w", err)
	}
	if err := writePrivate(i.rollbackRecoveryEventPath(), append(data, '\n')); err != nil {
		return fmt.Errorf("persist rollback event: %w", err)
	}
	if err := setFileOwnerToDirectoryOwner(i.rollbackRecoveryEventPath(), i.DataDir); err != nil {
		return fmt.Errorf("make rollback event available to the service account: %w", err)
	}
	return nil
}

func (i Installer) PendingRollbackEvent() (rollbackRecoveryRecord, bool, error) {
	var record rollbackRecoveryRecord
	path := i.rollbackRecoveryEventPath()
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return record, false, nil
	} else if err != nil {
		return rollbackRecoveryRecord{}, false, fmt.Errorf("inspect rollback event: %w", err)
	}
	owner, err := ownerOfPath(i.DataDir)
	if err != nil {
		return rollbackRecoveryRecord{}, false, fmt.Errorf("inspect rollback event owner: %w", err)
	}
	if err := verifyOwnedPrivateFile(path, owner); err != nil {
		return rollbackRecoveryRecord{}, false, fmt.Errorf("validate rollback event file: %w", err)
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return record, false, nil
	}
	if err != nil {
		return record, false, fmt.Errorf("read rollback event: %w", err)
	}
	if len(data) > 4096 {
		return record, false, errors.New("rollback event exceeds the size limit")
	}
	if err := json.Unmarshal(data, &record); err != nil || !validUpdateVersion(record.PreviousVersion) || !validUpdateVersion(record.AttemptedVersion) || record.FailureStage == "" || record.Reason == "" {
		return rollbackRecoveryRecord{}, false, errors.New("rollback event is invalid")
	}
	return record, true, nil
}

func (i Installer) AcknowledgeRollbackEvent() error {
	err := os.Remove(i.rollbackRecoveryEventPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (i Installer) completeRollback(files *rollbackFiles, record pendingUpdateRecord) error {
	if err := i.writeRollbackRecoveryEvent(rollbackRecoveryRecord{
		PreviousVersion:  record.PreviousVersion,
		AttemptedVersion: record.AttemptedVersion,
		FailureStage:     record.FailureStage,
		Reason:           record.Reason,
	}); err != nil {
		return err
	}
	return i.clearPendingUpdate(files, record.AttemptedVersion, false)
}
