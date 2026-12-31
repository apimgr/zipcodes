package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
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

type WindowsRollbackNotice struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	FailureStage     string `json:"failure_stage"`
	Reason           string `json:"reason"`
}

func (i Installer) pendingHintPath() (string, error) {
	return i.dataFilePath("update-pending")
}

func (i Installer) dataFilePath(name string) (string, error) {
	dataDir, err := i.dataDirectory()
	if err != nil {
		return "", fmt.Errorf("resolve update data directory %s: %w", i.DataDir, err)
	}
	path := filepath.Join(dataDir, name)
	resolved, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return "", fmt.Errorf("resolve update data file %s: %w", path, err)
	}
	if filepath.Clean(path) != filepath.Clean(resolved) {
		log.Printf("INFO: resolved app path %s -> %s", path, resolved)
	}
	return resolved, nil
}

func (i Installer) stagingPath(name string) (string, error) {
	directory, err := i.directory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, name), nil
}

func (i Installer) ensureUpdateDirectory(create bool) (string, error) {
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return "", err
	}
	dataDir, err := i.dataDirectory()
	if err != nil {
		return "", fmt.Errorf("resolve update data directory %s: %w", i.DataDir, err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("prepare update data directory: %w", err)
	}
	dataInfo, err := os.Lstat(dataDir)
	if err != nil || !dataInfo.IsDir() || dataInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("update data path is not a real directory")
	}
	dataOwner, err := ownerOfPath(dataDir)
	if err != nil {
		return "", fmt.Errorf("inspect update data directory owner: %w", err)
	}
	linkPath := filepath.Join(dataDir, "update")
	if create {
		if err := os.Mkdir(linkPath, 0o700); err != nil && !os.IsExist(err) {
			return "", fmt.Errorf("create update staging directory: %w", err)
		}
	}
	directory := i.resolvedUpdateDir
	info, err := os.Lstat(directory)
	if os.IsNotExist(err) && create {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return "", fmt.Errorf("create update staging target %s: %w", directory, err)
		}
		info, err = os.Lstat(directory)
	}
	if err != nil {
		return "", fmt.Errorf("inspect update staging directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("update staging directory is not private and real")
	}
	owner, err := ownerOfPath(directory)
	if err != nil || owner != dataOwner {
		return "", errors.New("update staging directory has an unexpected owner")
	}
	if !stagingDirectoryModeIsPrivate(info) {
		if !create {
			return "", errors.New("update staging directory is not private and real")
		}
		if err := os.Chmod(directory, 0o700); err != nil {
			return "", fmt.Errorf("secure update staging directory: %w", err)
		}
		info, err = os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !stagingDirectoryModeIsPrivate(info) {
			return "", errors.New("update staging directory is not private and real")
		}
	}
	return dataOwner, nil
}

func (i Installer) PendingHintExists() (bool, error) {
	path, err := i.pendingHintPath()
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(path)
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
	target, err := classifyPendingInstallTarget(current, i.ConfigDir, i.StartedElevated)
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
	hintPath, err := i.pendingHintPath()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(hintPath); err == nil {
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
	target, err := classifyPendingInstallTarget(current, i.ConfigDir, i.StartedElevated)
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
	hintPath, err := i.pendingHintPath()
	if err != nil {
		return err
	}
	if err := writePrivate(hintPath, []byte(attemptedVersion+"\n")); err != nil {
		return fmt.Errorf("write pending update hint: %w", err)
	}
	if err := writePrivate(files.pending, append(data, '\n')); err != nil {
		_ = os.Remove(hintPath)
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

func (i Installer) PendingVersions() (string, string, bool, error) {
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return "", "", false, err
	}
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return "", "", false, err
	}
	record, err := readPendingUpdate(files.pending, target.owner, files)
	if os.IsNotExist(err) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if filepath.Clean(record.InstallPath) != current {
		return "", "", false, errors.New("pending update metadata names a different installation")
	}
	return record.PreviousVersion, record.AttemptedVersion, true, nil
}

func (i Installer) pendingPaths() (string, *rollbackFiles, installTarget, error) {
	current, err := i.currentBinaryPath()
	if err != nil {
		return "", nil, installTarget{}, err
	}
	target, err := classifyPendingInstallTarget(current, i.ConfigDir, i.StartedElevated)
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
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
	marker, err := i.stagingPath(attempt + ".attempt")
	if err != nil {
		return err
	}
	consumedMarker, err := i.stagingPath(attempt + ".attempt.consumed")
	if err != nil {
		return err
	}
	for _, path := range []string{marker, consumedMarker} {
		if err := removeOwnedAttemptMarker(path, directoryOwner); err != nil {
			return err
		}
	}
	if err := writePrivate(marker, []byte(attempt+"\n")); err != nil {
		return fmt.Errorf("write service-owned update attempt marker: %w", err)
	}
	updateDir, err := i.directory()
	if err != nil {
		_ = removeStagedFile(marker)
		return err
	}
	if err := setFileOwnerToDirectoryOwner(marker, updateDir); err != nil {
		_ = removeStagedFile(marker)
		return fmt.Errorf("make update attempt marker service-owned: %w", err)
	}
	record.Attempt = attempt
	if err := writePendingUpdateRecord(files.pending, record); err != nil {
		_ = removeStagedFile(marker)
		return err
	}
	return nil
}

func (i Installer) SetWindowsPendingAttempt(attempt string) error {
	return i.SetPendingAttempt(attempt)
}

func (i Installer) ConsumePendingAttempt() (bool, error) {
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return false, err
	}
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
	marker, err := i.stagingPath(record.AttemptedVersion + ".attempt")
	if err != nil {
		return false, err
	}
	consumedMarker, err := i.stagingPath(record.AttemptedVersion + ".attempt.consumed")
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(consumedMarker); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("inspect consumed update attempt marker: %w", err)
	}
	markerFile, err := openOwnedStagingFile(marker, directoryOwner)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("validate update attempt marker: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(markerFile, 129))
	if closeErr := markerFile.Close(); err == nil {
		err = closeErr
	}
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
	updateDir, err := i.directory()
	if err != nil {
		return false, err
	}
	if err := syncDirectory(updateDir); err != nil {
		return false, fmt.Errorf("sync consumed update attempt marker: %w", err)
	}
	return true, nil
}

func (i Installer) ConsumeWindowsPendingAttempt() (bool, error) {
	return i.ConsumePendingAttempt()
}

func removeOwnedAttemptMarker(path, owner string) error {
	if err := verifyOwnedPrivateFile(path, owner); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("validate stale Windows update attempt marker: %w", err)
	}
	if err := removeStagedFile(path); err != nil {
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return PendingUpdateResult{}, err
	}
	current, files, target, err := i.pendingPaths()
	if err != nil {
		return PendingUpdateResult{}, err
	}
	if _, err := os.Lstat(files.pending); os.IsNotExist(err) {
		hintPath, hintPathErr := i.pendingHintPath()
		if hintPathErr != nil {
			return PendingUpdateResult{}, hintPathErr
		}
		if _, hintErr := os.Lstat(hintPath); hintErr == nil {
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
	if pendingServiceReadOnly(i.StartedElevated) {
		return result, errors.New("windows service cannot finalize or roll back a pending update")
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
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
	marker, err := i.stagingPath(version + ".attempt.consumed")
	if err != nil {
		return err
	}
	markerFile, err := openOwnedStagingFile(marker, directoryOwner)
	if err != nil {
		return fmt.Errorf("validate consumed update attempt marker: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(markerFile, 129))
	if closeErr := markerFile.Close(); err == nil {
		err = closeErr
	}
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return fmt.Errorf("validate update readiness directory: %w", err)
	}
	path, err := i.stagingPath(version + ".ready")
	if err != nil {
		return err
	}
	return writePrivate(path, []byte(version+"\n"))
}

func (i Installer) updateReady(version string) (bool, error) {
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return false, err
	}
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return false, err
	}
	path, err := i.stagingPath(version + ".ready")
	if err != nil {
		return false, err
	}
	markerFile, err := openOwnedStagingFile(path, directoryOwner)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("validate update readiness marker: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(markerFile, 129))
	if closeErr := markerFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, fmt.Errorf("read update readiness marker: %w", err)
	}
	return string(data) == version+"\n", nil
}

func (i Installer) WaitForUpdateReady(ctx context.Context, version string, interval time.Duration) error {
	if !validUpdateVersion(version) {
		return errors.New("update readiness version is invalid")
	}
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return fmt.Errorf("validate update staging directory before cleanup: %w", err)
	}
	hintPath, err := i.pendingHintPath()
	if err != nil {
		return err
	}
	readyPath, err := i.stagingPath(version + ".ready")
	if err != nil {
		return err
	}
	attemptPath, err := i.stagingPath(version + ".attempt")
	if err != nil {
		return err
	}
	consumedPath, err := i.stagingPath(version + ".attempt.consumed")
	if err != nil {
		return err
	}
	updateDir, err := i.directory()
	if err != nil {
		return err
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
	if err := os.Remove(hintPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove pending update hint: %w", err)
	}
	if err := removeStagedFile(readyPath); err != nil {
		return fmt.Errorf("remove update readiness marker: %w", err)
	}
	if err := removeStagedFile(attemptPath); err != nil {
		return fmt.Errorf("remove Windows update attempt marker: %w", err)
	}
	if err := removeStagedFile(consumedPath); err != nil {
		return fmt.Errorf("remove consumed Windows update attempt marker: %w", err)
	}
	if err := syncDirectory(files.dir); err != nil {
		return fmt.Errorf("sync update installation directory: %w", err)
	}
	if err := syncDirectory(updateDir); err != nil {
		return fmt.Errorf("sync update staging directory: %w", err)
	}
	return syncDirectory(i.DataDir)
}

func (i Installer) rollbackRecoveryEventPath() (string, error) {
	return i.dataFilePath("update-rollback-event.json")
}

func (i Installer) WriteWindowsHelperFailure(record WindowsHelperFailure) error {
	if !validUpdateVersion(record.Version) || record.FailureStage == "" || record.Reason == "" || len(record.Reason) > 2048 {
		return errors.New("windows helper failure record is invalid")
	}
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode Windows helper failure: %w", err)
	}
	path, err := i.stagingPath("windows-helper-failure.json")
	if err != nil {
		return err
	}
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return record, false, err
	}
	path, err := i.stagingPath("windows-helper-failure.json")
	if err != nil {
		return record, false, err
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return record, false, nil
	} else if err != nil {
		return record, false, fmt.Errorf("inspect Windows helper failure: %w", err)
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return record, false, err
	}
	file, err := openOwnedStagingFile(path, owner)
	if err != nil {
		return record, false, fmt.Errorf("validate Windows helper failure: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return record, false, fmt.Errorf("read Windows helper failure: %w", err)
	}
	if len(data) > 4096 || json.Unmarshal(data, &record) != nil || !validUpdateVersion(record.Version) || record.FailureStage == "" || record.Reason == "" || len(record.Reason) > 2048 {
		return WindowsHelperFailure{}, false, errors.New("windows helper failure record is invalid")
	}
	return record, true, nil
}

func (i Installer) AcknowledgeWindowsHelperFailure() error {
	path, err := i.stagingPath("windows-helper-failure.json")
	if err != nil {
		return err
	}
	return removeStagedFile(path)
}

func (i Installer) WriteWindowsRollbackNotice(record WindowsRollbackNotice) error {
	if !validUpdateVersion(record.PreviousVersion) || !validUpdateVersion(record.AttemptedVersion) || record.PreviousVersion == record.AttemptedVersion || strings.TrimSpace(record.FailureStage) == "" || strings.TrimSpace(record.Reason) == "" || len(record.Reason) > 2048 {
		return errors.New("windows rollback notice is invalid")
	}
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	directoryOwner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return err
	}
	path, err := i.stagingPath(record.AttemptedVersion + ".rolled_back")
	if err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode Windows rollback notice: %w", err)
	}
	if err := writePrivate(path, append(data, '\n')); err != nil {
		return fmt.Errorf("persist Windows rollback notice: %w", err)
	}
	if err := setFileOwnerToDirectoryOwner(path, filepath.Dir(path)); err != nil {
		return fmt.Errorf("make Windows rollback notice service-owned: %w", err)
	}
	if directoryOwner == "" {
		return errors.New("windows rollback notice directory owner is unavailable")
	}
	return nil
}

func (i Installer) PendingWindowsRollbackNotices() ([]WindowsRollbackNotice, error) {
	records := make([]WindowsRollbackNotice, 0)
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return nil, err
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		if os.IsNotExist(err) {
			return records, nil
		}
		return nil, err
	}
	directory, err := i.directory()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("list Windows rollback notices: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".rolled_back") {
			continue
		}
		version := strings.TrimSuffix(name, ".rolled_back")
		if !validUpdateVersion(version) {
			return nil, errors.New("windows rollback notice filename is invalid")
		}
		path := filepath.Join(directory, name)
		file, err := openOwnedStagingFile(path, owner)
		if err != nil {
			return nil, fmt.Errorf("validate Windows rollback notice: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(file, 4097))
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, fmt.Errorf("read Windows rollback notice: %w", err)
		}
		var record WindowsRollbackNotice
		if len(data) > 4096 || json.Unmarshal(data, &record) != nil || !validUpdateVersion(record.PreviousVersion) || record.AttemptedVersion != version || strings.TrimSpace(record.FailureStage) == "" || strings.TrimSpace(record.Reason) == "" || len(record.Reason) > 2048 {
			return nil, errors.New("windows rollback notice is invalid")
		}
		records = append(records, record)
	}
	return records, nil
}

func (i Installer) AcknowledgeWindowsRollbackNotice(version string) error {
	if !validUpdateVersion(version) {
		return errors.New("windows rollback notice version is invalid")
	}
	path, err := i.stagingPath(version + ".rolled_back")
	if err != nil {
		return err
	}
	return removeStagedFile(path)
}

func (i Installer) writeRollbackRecoveryEvent(record rollbackRecoveryRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode rollback event: %w", err)
	}
	path, err := i.rollbackRecoveryEventPath()
	if err != nil {
		return err
	}
	if err := writePrivate(path, append(data, '\n')); err != nil {
		return fmt.Errorf("persist rollback event: %w", err)
	}
	dataDir, err := i.dataDirectory()
	if err != nil {
		return err
	}
	if err := setFileOwnerToDirectoryOwner(path, dataDir); err != nil {
		return fmt.Errorf("make rollback event available to the service account: %w", err)
	}
	return nil
}

func (i Installer) PendingRollbackEvent() (rollbackRecoveryRecord, bool, error) {
	var record rollbackRecoveryRecord
	path, err := i.rollbackRecoveryEventPath()
	if err != nil {
		return record, false, err
	}
	owner, err := ownerOfPath(filepath.Dir(path))
	if err != nil {
		return rollbackRecoveryRecord{}, false, fmt.Errorf("inspect rollback event owner: %w", err)
	}
	file, err := openOwnedStagingFile(path, owner)
	if os.IsNotExist(err) {
		return record, false, nil
	}
	if err != nil {
		return rollbackRecoveryRecord{}, false, fmt.Errorf("validate rollback event file: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if closeErr := file.Close(); err == nil {
		err = closeErr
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
	path, err := i.rollbackRecoveryEventPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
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
