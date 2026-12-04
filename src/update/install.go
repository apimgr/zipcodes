package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Installer struct {
	DataDir                   string
	ConfigDir                 string
	currentBinaryPathOverride string
	CurrentVersion            string
	BuildEpoch                int64
	StartedElevated           bool
	HTTPClient                *http.Client
}

func (i Installer) directory() string { return filepath.Join(i.DataDir, "update") }

func (i Installer) currentBinaryPath() (string, error) {
	if strings.TrimSpace(i.currentBinaryPathOverride) != "" {
		path, err := filepath.Abs(i.currentBinaryPathOverride)
		if err != nil {
			return "", fmt.Errorf("resolve installed executable: %w", err)
		}
		return path, nil
	}
	return currentExecutablePath()
}

func (i Installer) Stage(ctx context.Context, release Release) error {
	if err := i.rejectStageWhilePending(); err != nil {
		return err
	}
	name := BinaryName(runtime.GOOS, runtime.GOARCH)
	if _, err := i.ensureUpdateDirectory(true); err != nil {
		return err
	}
	dir := i.directory()
	newPath := filepath.Join(dir, "zipcodes.new")
	_ = os.Remove(newPath)
	if _, err := DownloadVerified(ctx, nil, release, name, newPath); err != nil {
		return err
	}
	if err := writePrivate(filepath.Join(dir, "zipcodes.sha256"), []byte(mustHashFile(newPath)+"\n")); err != nil {
		_ = os.Remove(newPath)
		return err
	}
	if err := writePrivate(filepath.Join(dir, "zipcodes.version"), []byte(release.Tag+"\n")); err != nil {
		_ = os.Remove(newPath)
		return err
	}
	return nil
}

func mustHashFile(path string) string {
	data, _ := os.ReadFile(path)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func writePrivate(path string, data []byte) error {
	directory := filepath.Dir(path)
	tmp, err := os.CreateTemp(directory, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func (i Installer) ApplyStaged() (bool, error) {
	dir := i.directory()
	dirInfo, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect staged update directory: %w", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0o077 != 0 {
		return false, errors.New("staged update directory is not a private real directory")
	}
	expectedOwner, err := ownerOfPath(i.DataDir)
	if err != nil {
		return false, fmt.Errorf("inspect staged update owner: %w", err)
	}
	directoryOwner, err := ownerOfPath(dir)
	if err != nil || directoryOwner != expectedOwner {
		return false, errors.New("staged update directory has an unexpected owner")
	}
	newPath := filepath.Join(dir, "zipcodes.new")
	versionFile, err := openOwnedStagingFile(filepath.Join(dir, "zipcodes.version"), expectedOwner)
	if os.IsNotExist(err) {
		if err := i.removeStagedArtifacts(); err != nil {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		i.removeStaged()
		return false, fmt.Errorf("open staged update version: %w", err)
	}
	versionBytes, err := io.ReadAll(io.LimitReader(versionFile, 129))
	if closeErr := versionFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		i.removeStaged()
		return false, fmt.Errorf("read staged update version: %w", err)
	}
	version := strings.TrimSpace(string(versionBytes))
	if len(versionBytes) > 128 || !validUpdateVersion(version) {
		i.removeStaged()
		return false, errors.New("staged update version is invalid")
	}
	if compareVersions(version, i.CurrentVersion) <= 0 {
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("staged version %s is not newer than %s", version, i.CurrentVersion))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	checksum, err := i.releaseChecksum(ctx, version, BinaryName(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("fetch official release checksum: %w", err))
	}
	current, err := i.currentBinaryPath()
	if err != nil {
		i.removeStaged()
		return i.failApply(version, err)
	}
	stagedFile, err := openOwnedStagingFile(newPath, expectedOwner)
	if err != nil {
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("open staged update binary: %w", err))
	}
	local, err := copyOpenedFileBesideExecutable(current, stagedFile)
	closeErr := stagedFile.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		i.removeStaged()
		return i.failApply(version, err)
	}
	defer func() { _ = os.Remove(local) }()
	if err := verifyFile(local, checksum); err != nil {
		i.removeStaged()
		return i.failApply(version, err)
	}
	rollback, err := i.prepareRollback(current)
	if err != nil {
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("prepare rollback snapshot: %w", err))
	}
	if err := rollback.promote(); err != nil {
		_ = rollback.cleanupStages()
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("publish rollback snapshot: %w", err))
	}
	if err := i.writePendingUpdate(rollback, current, version); err != nil {
		_ = rollback.restorePrevious()
		_ = rollback.cleanupStages()
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("record pending update: %w", err))
	}
	if err := setWindowsUpdateFailureContext(i.DataDir, i.ConfigDir, version); err != nil {
		_ = os.Remove(rollback.pending)
		_ = os.Remove(i.pendingHintPath())
		if rollbackErr := rollback.restorePrevious(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("restore previous rollback snapshot: %w", rollbackErr))
		}
		_ = rollback.cleanupStages()
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("prepare Windows update failure handoff: %w", err))
	}
	if err := replaceBinary(current, local); err != nil {
		_ = os.Remove(rollback.pending)
		_ = os.Remove(i.pendingHintPath())
		if rollbackErr := rollback.restorePrevious(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("restore previous rollback snapshot: %w", rollbackErr))
		}
		_ = rollback.cleanupStages()
		i.removeStaged()
		return i.failApply(version, err)
	}
	if err := rollback.finish(); err != nil {
		return true, fmt.Errorf("finalize rollback snapshot preparation: %w", err)
	}
	if err := os.Remove(filepath.Join(dir, "zipcodes.new")); err != nil && !os.IsNotExist(err) {
		return true, fmt.Errorf("remove staged update binary: %w", err)
	}
	for _, name := range []string{"zipcodes.sha256", "zipcodes.version"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return true, fmt.Errorf("remove staged update metadata: %w", err)
		}
	}
	_ = os.Remove(current + ".old")
	return true, nil
}

func (i Installer) installedEventPath() string {
	return filepath.Join(i.DataDir, "update-installed-event")
}

// EmitPendingInstalledEvent emits the durable success event after restart. The
// marker remains until the app acknowledges delivery to its notification path.
func (i Installer) EmitPendingInstalledEvent() (bool, error) {
	previous, version, found, err := i.PendingInstalledEventVersions()
	if err != nil || !found {
		return false, err
	}
	if version != i.CurrentVersion {
		if err := i.AcknowledgeInstalledEvent(); err != nil {
			return false, fmt.Errorf("remove stale installed-update notification: %w", err)
		}
		return false, nil
	}
	EmitEvent(Event{Name: "update_installed", PreviousVersion: previous, Version: version})
	return true, nil
}

func (i Installer) PendingInstalledEventVersions() (string, string, bool, error) {
	data, err := os.ReadFile(i.installedEventPath())
	if os.IsNotExist(err) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	versions := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(versions) != 2 || !validUpdateVersion(versions[0]) || !validUpdateVersion(versions[1]) {
		return "", "", false, fmt.Errorf("invalid installed version marker")
	}
	return versions[0], versions[1], true, nil
}

func (i Installer) writeInstalledEventVersion(previousVersion, version string) error {
	if !validUpdateVersion(previousVersion) || !validUpdateVersion(version) {
		return fmt.Errorf("invalid installed version")
	}
	path := i.installedEventPath()
	if err := writePrivate(path, []byte(previousVersion+"\n"+version+"\n")); err != nil {
		return err
	}
	if err := setFileOwnerToDirectoryOwner(path, i.DataDir); err != nil {
		return fmt.Errorf("set installed-update marker owner: %w", err)
	}
	return nil
}

// AcknowledgeInstalledEvent removes the durable marker after the app has
// handed the event to its configured notification manager.
func (i Installer) AcknowledgeInstalledEvent() error {
	err := os.Remove(i.installedEventPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func validUpdateVersion(version string) bool {
	if version == "" || version == "." || version == ".." || len(version) > 128 {
		return false
	}
	for _, r := range version {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-+_", r) {
			return false
		}
	}
	return true
}

// releaseChecksum refetches the official release metadata and digest during privileged startup.
func (i Installer) releaseChecksum(ctx context.Context, version, binaryName string) (string, error) {
	client := i.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	releases, err := ListReleases(ctx, client)
	if err != nil {
		return "", err
	}
	for _, release := range releases {
		if release.Tag != version {
			continue
		}
		checksumURL, err := AssetURL(release, "sha256.txt")
		if err != nil {
			return "", err
		}
		return fetchChecksum(ctx, client, checksumURL, binaryName)
	}
	return "", fmt.Errorf("official release %s was not found", version)
}

func copyBesideExecutable(current, staged string) (string, error) {
	input, err := os.Open(staged)
	if err != nil {
		return "", err
	}
	defer func() { _ = input.Close() }()
	output, err := os.CreateTemp(filepath.Dir(current), ".zipcodes-update-*")
	if err != nil {
		return "", err
	}
	path := output.Name()
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := output.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	info, err := os.Stat(current)
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := os.Chmod(path, info.Mode().Perm()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func (i Installer) removeStaged() { _ = i.removeStagedArtifacts() }

func openOwnedStagingFile(path, expectedOwner string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || !stagingFileModeIsPrivate(before) {
		return nil, errors.New("staged update file is not a private regular file")
	}
	if err := verifyOwnedPrivateFile(path, expectedOwner); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("staged update file changed while opening")
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("staged update file changed while opening")
	}
	if err := verifyOwnedPrivateFile(path, expectedOwner); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func copyOpenedFileBesideExecutable(current string, input io.Reader) (string, error) {
	output, err := os.CreateTemp(filepath.Dir(current), ".zipcodes-update-*")
	if err != nil {
		return "", err
	}
	path := output.Name()
	if err := output.Chmod(0o600); err != nil {
		_ = output.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := output.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	info, err := os.Stat(current)
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := os.Chmod(path, info.Mode().Perm()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func (i Installer) removeStagedArtifacts() error {
	for _, name := range []string{"zipcodes.new", "zipcodes.sha256", "zipcodes.version"} {
		path := filepath.Join(i.directory(), name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (i Installer) FailedVersion() string {
	if _, err := os.Lstat(i.DataDir); err != nil {
		return ""
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return ""
	}
	file, err := openOwnedStagingFile(filepath.Join(i.directory(), "failed-version"), owner)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil || len(data) > 128 {
		return ""
	}
	version := strings.TrimSpace(string(data))
	if !validUpdateVersion(version) {
		return ""
	}
	return version
}

func (i Installer) failApply(version string, cause error) (bool, error) {
	if err := i.markFailed(version); err != nil {
		cause = errors.Join(cause, fmt.Errorf("record failed update version: %w", err))
	}
	return false, cause
}

func (i Installer) markFailed(version string) error {
	if !validUpdateVersion(version) {
		return errors.New("failed update version is invalid")
	}
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return err
	}
	path := filepath.Join(i.directory(), "failed-version")
	if err := writePrivate(path, []byte(version+"\n")); err != nil {
		return err
	}
	return setFileOwnerToDirectoryOwner(path, i.DataDir)
}

func (i Installer) MarkFailure(version string) error { return i.markFailed(version) }

func verifyFile(path, expected string) error {
	if len(expected) != 64 {
		return fmt.Errorf("invalid staged checksum")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(hash[:]), expected) {
		return fmt.Errorf("staged update checksum mismatch")
	}
	return nil
}

func (i Installer) Check(ctx context.Context, branch string, deferDays int, scheduled bool, now time.Time) (*Release, error) {
	releases, err := ListReleases(ctx, nil)
	if err != nil {
		return nil, err
	}
	return SelectRelease(releases, branch, i.CurrentVersion, i.BuildEpoch, now, deferDays, scheduled), nil
}

func BuildEpochValue(value string) int64 { n, _ := strconv.ParseInt(value, 10, 64); return n }
