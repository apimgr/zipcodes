package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
)

type Installer struct {
	DataDir                   string
	ConfigDir                 string
	resolvedDataDir           string
	resolvedUpdateDir         string
	currentBinaryPathOverride string
	CurrentVersion            string
	BuildEpoch                int64
	StartedElevated           bool
	HTTPClient                *http.Client
}

func (i Installer) dataDirectory() (string, error) {
	if i.resolvedDataDir != "" {
		return i.resolvedDataDir, nil
	}
	return projectpaths.ResolveAppFileTarget(i.DataDir)
}

// ResolvePaths resolves the updater's app-owned directories once for the
// lifetime of this installer value. Callers that serve a long-running process
// retain the returned value and pass copies to each update operation.
func (i Installer) ResolvePaths() (Installer, error) {
	if i.resolvedDataDir != "" && i.resolvedUpdateDir != "" {
		return i, nil
	}
	dataDir, err := projectpaths.ResolveAppFileTarget(i.DataDir)
	if err != nil {
		return Installer{}, fmt.Errorf("resolve update data directory %s: %w", i.DataDir, err)
	}
	updatePath := filepath.Join(dataDir, "update")
	updateDir, err := projectpaths.ResolveAppFileTarget(updatePath)
	if err != nil {
		return Installer{}, fmt.Errorf("resolve update staging directory %s: %w", updatePath, err)
	}
	if filepath.Clean(i.DataDir) != filepath.Clean(dataDir) {
		log.Printf("INFO: resolved app path %s -> %s", i.DataDir, dataDir)
	}
	if filepath.Clean(updatePath) != filepath.Clean(updateDir) {
		log.Printf("INFO: resolved app path %s -> %s", updatePath, updateDir)
	}
	i.resolvedDataDir = dataDir
	i.resolvedUpdateDir = updateDir
	return i, nil
}

func (i Installer) directory() (string, error) {
	if i.resolvedUpdateDir != "" {
		return i.resolvedUpdateDir, nil
	}
	dataDir, err := i.dataDirectory()
	if err != nil {
		return "", fmt.Errorf("resolve update data directory %s: %w", i.DataDir, err)
	}
	updateDir := filepath.Join(dataDir, "update")
	resolved, err := projectpaths.ResolveAppFileTarget(updateDir)
	if err != nil {
		return "", fmt.Errorf("resolve update staging directory %s: %w", updateDir, err)
	}
	if filepath.Clean(updateDir) != filepath.Clean(resolved) {
		log.Printf("INFO: resolved app path %s -> %s", updateDir, resolved)
	}
	return resolved, nil
}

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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	if err := i.rejectStageWhilePending(); err != nil {
		return err
	}
	name := BinaryName(runtime.GOOS, runtime.GOARCH)
	if _, err := i.ensureUpdateDirectory(true); err != nil {
		return err
	}
	dir := i.resolvedUpdateDir
	if err := i.removeStagedArtifacts(); err != nil {
		return fmt.Errorf("clear previous staged update: %w", err)
	}
	newPath := filepath.Join(dir, "zipcodes.new")
	if _, err := DownloadVerified(ctx, nil, release, name, newPath); err != nil {
		return err
	}
	checksum, err := hashFile(newPath)
	if err != nil {
		_ = removeStagedFile(newPath)
		return fmt.Errorf("read staged update binary for checksum: %w", err)
	}
	if err := writePrivate(filepath.Join(dir, "zipcodes.sha256"), []byte(checksum+"\n")); err != nil {
		_ = removeStagedFile(newPath)
		return err
	}
	if err := writePrivate(filepath.Join(dir, "zipcodes.version"), []byte(release.Tag+"\n")); err != nil {
		_ = removeStagedFile(newPath)
		return err
	}
	return nil
}

func writePrivate(path string, data []byte) error {
	if err := validatePrivateWriteTarget(path); err != nil {
		return err
	}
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
	if err := validatePrivateWriteTarget(path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func validatePrivateWriteTarget(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect private update file %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse to replace symlinked update file %s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("update file %s is not a regular file", path)
	}
	return nil
}

func removeStagedFile(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse to remove symlinked staged file %s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("staged update path %s is not a regular file", path)
	}
	return os.Remove(path)
}

func (i Installer) ApplyStaged() (bool, error) {
	resolved, err := i.ResolvePaths()
	if err != nil {
		return false, err
	}
	i = resolved
	dir := i.resolvedUpdateDir
	if dir == "" {
		return false, errors.New("update staging directory was not resolved")
	}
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
		if hintPath, hintErr := i.pendingHintPath(); hintErr == nil {
			_ = os.Remove(hintPath)
		} else {
			err = errors.Join(err, hintErr)
		}
		if rollbackErr := rollback.restorePrevious(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("restore previous rollback snapshot: %w", rollbackErr))
		}
		_ = rollback.cleanupStages()
		i.removeStaged()
		return i.failApply(version, fmt.Errorf("prepare Windows update failure handoff: %w", err))
	}
	if err := replaceBinary(current, local); err != nil {
		_ = os.Remove(rollback.pending)
		if hintPath, hintErr := i.pendingHintPath(); hintErr == nil {
			_ = os.Remove(hintPath)
		} else {
			err = errors.Join(err, hintErr)
		}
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
	if err := removeStagedFile(filepath.Join(dir, "zipcodes.new")); err != nil {
		return true, fmt.Errorf("remove staged update binary: %w", err)
	}
	for _, name := range []string{"zipcodes.sha256", "zipcodes.version"} {
		if err := removeStagedFile(filepath.Join(dir, name)); err != nil {
			return true, fmt.Errorf("remove staged update metadata: %w", err)
		}
	}
	_ = os.Remove(current + ".old")
	return true, nil
}

func (i Installer) installedEventPath() (string, error) {
	return i.dataFilePath("update-installed-event")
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
	path, err := i.installedEventPath()
	if err != nil {
		return "", "", false, err
	}
	owner, err := ownerOfPath(filepath.Dir(path))
	if err != nil {
		return "", "", false, fmt.Errorf("inspect installed-update marker owner: %w", err)
	}
	file, err := openOwnedStagingFile(path, owner)
	if os.IsNotExist(err) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("validate installed-update marker: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, 259))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read installed-update marker: %w", err)
	}
	versions := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(data) > 258 || len(versions) != 2 || !validUpdateVersion(versions[0]) || !validUpdateVersion(versions[1]) {
		return "", "", false, fmt.Errorf("invalid installed version marker")
	}
	return versions[0], versions[1], true, nil
}

func (i Installer) writeInstalledEventVersion(previousVersion, version string) error {
	if !validUpdateVersion(previousVersion) || !validUpdateVersion(version) {
		return fmt.Errorf("invalid installed version")
	}
	path, err := i.installedEventPath()
	if err != nil {
		return err
	}
	if err := writePrivate(path, []byte(previousVersion+"\n"+version+"\n")); err != nil {
		return err
	}
	if err := setFileOwnerToDirectoryOwner(path, filepath.Dir(path)); err != nil {
		return fmt.Errorf("set installed-update marker owner: %w", err)
	}
	return nil
}

// AcknowledgeInstalledEvent removes the durable marker after the app has
// handed the event to its configured notification manager.
func (i Installer) AcknowledgeInstalledEvent() error {
	path, err := i.installedEventPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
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
	directory, err := i.directory()
	if err != nil {
		return err
	}
	for _, name := range []string{"zipcodes.new", "zipcodes.sha256", "zipcodes.version"} {
		path := filepath.Join(directory, name)
		if err := removeStagedFile(path); err != nil {
			return err
		}
	}
	return nil
}

// FirstNotice records the latest version whose availability was announced.
func (i Installer) FirstNotice(version string) (bool, error) {
	if !validUpdateVersion(version) {
		return false, errors.New("update notice version is invalid")
	}
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return false, err
	}
	owner, err := i.ensureUpdateDirectory(true)
	if err != nil {
		return false, err
	}
	path := filepath.Join(i.resolvedUpdateDir, "notified-version")
	file, err := openOwnedStagingFile(path, owner)
	if err == nil {
		data, readErr := io.ReadAll(io.LimitReader(file, 129))
		if closeErr := file.Close(); readErr == nil {
			readErr = closeErr
		}
		if readErr != nil {
			return false, fmt.Errorf("read update notice marker: %w", readErr)
		}
		if len(data) <= 128 && strings.TrimSpace(string(data)) == version {
			return false, nil
		}
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("validate update notice marker: %w", err)
	}
	if err := writePrivate(path, []byte(version+"\n")); err != nil {
		return false, fmt.Errorf("write update notice marker: %w", err)
	}
	if err := setFileOwner(path, owner); err != nil {
		return false, fmt.Errorf("set update notice marker owner: %w", err)
	}
	return true, nil
}

func (i Installer) FailedVersion() string {
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return ""
	}
	if _, err := os.Lstat(i.DataDir); err != nil {
		return ""
	}
	owner, err := i.ensureUpdateDirectory(false)
	if err != nil {
		return ""
	}
	file, err := openOwnedStagingFile(filepath.Join(i.resolvedUpdateDir, "failed-version"), owner)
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
	var err error
	i, err = i.ResolvePaths()
	if err != nil {
		return err
	}
	if _, err := i.ensureUpdateDirectory(false); err != nil {
		return err
	}
	directory := i.resolvedUpdateDir
	path := filepath.Join(directory, "failed-version")
	if err := writePrivate(path, []byte(version+"\n")); err != nil {
		return err
	}
	return setFileOwnerToDirectoryOwner(path, directory)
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
