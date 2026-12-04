package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type rollbackMetadata struct {
	Version string `json:"version"`
	GOOS    string `json:"goos"`
	GOARCH  string `json:"goarch"`
	Owner   string `json:"owner"`
	Mode    uint32 `json:"mode"`
	SHA256  string `json:"sha256"`
}

type rollbackFiles struct {
	binary      string
	metadata    string
	pending     string
	dir         string
	owner       string
	mode        os.FileMode
	stageBin    string
	stageMeta   string
	backupBin   string
	backupMeta  string
	promoted    bool
	hadPrevious bool
}

func (i Installer) ValidateCurrentInstall() error {
	current, err := currentExecutablePath()
	if err != nil {
		return err
	}
	_, err = classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	return err
}

func (i Installer) Rollback() error {
	current, err := currentExecutablePath()
	if err != nil {
		return fmt.Errorf("resolve installed executable: %w", err)
	}
	target, err := classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	if err != nil {
		return err
	}
	files, err := rollbackLocation(target, current)
	if err != nil {
		return err
	}
	if err := prepareRollbackDirectory(files.dir, target); err != nil {
		return err
	}
	return restoreRollbackFile(current, files, target)
}

func restoreRollbackFile(current string, files *rollbackFiles, target installTarget) error {
	metadata, err := readRollbackMetadata(files, target)
	if err != nil {
		return err
	}
	staged, err := copyBesideExecutable(current, files.binary)
	if err != nil {
		return fmt.Errorf("stage rollback binary: %w", err)
	}
	defer func() { _ = os.Remove(staged) }()
	if err := setFileOwner(staged, metadata.Owner); err != nil {
		return fmt.Errorf("restore rollback binary owner: %w", err)
	}
	if err := os.Chmod(staged, os.FileMode(metadata.Mode)); err != nil {
		return fmt.Errorf("set rollback binary permissions: %w", err)
	}
	if err := replaceBinary(current, staged); err != nil {
		return err
	}
	if err := os.Chmod(current, os.FileMode(metadata.Mode)); err != nil {
		return fmt.Errorf("restore rollback binary permissions: %w", err)
	}
	if err := syncDirectory(filepath.Dir(current)); err != nil {
		return fmt.Errorf("sync installed binary directory after rollback: %w", err)
	}
	return nil
}

func currentExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

func (i Installer) prepareRollback(current string) (*rollbackFiles, error) {
	target, err := classifyInstallTarget(current, i.ConfigDir, i.StartedElevated)
	if err != nil {
		return nil, err
	}
	files, err := rollbackLocation(target, current)
	if err != nil {
		return nil, err
	}
	if err := prepareRollbackDirectory(files.dir, target); err != nil {
		return nil, err
	}
	info, err := os.Lstat(current)
	if err != nil {
		return nil, fmt.Errorf("inspect installed executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("installed executable is not a regular file")
	}
	input, err := os.Open(current)
	if err != nil {
		return nil, fmt.Errorf("open installed executable: %w", err)
	}
	defer func() { _ = input.Close() }()

	stageBin, err := os.CreateTemp(files.dir, ".rollback-binary-*")
	if err != nil {
		return nil, fmt.Errorf("create rollback snapshot: %w", err)
	}
	files.stageBin = stageBin.Name()
	cleanup := func(cause error) (*rollbackFiles, error) {
		_ = stageBin.Close()
		_ = os.Remove(files.stageBin)
		if files.stageMeta != "" {
			_ = os.Remove(files.stageMeta)
		}
		return nil, cause
	}
	if err := stageBin.Chmod(0o600); err != nil {
		return cleanup(fmt.Errorf("secure rollback snapshot: %w", err))
	}
	digest := sha256.New()
	if _, err := io.Copy(stageBin, io.TeeReader(input, digest)); err != nil {
		return cleanup(fmt.Errorf("copy installed executable to rollback snapshot: %w", err))
	}
	if err := stageBin.Sync(); err != nil {
		return cleanup(fmt.Errorf("sync rollback snapshot: %w", err))
	}
	if err := stageBin.Close(); err != nil {
		_ = os.Remove(files.stageBin)
		return nil, fmt.Errorf("close rollback snapshot: %w", err)
	}
	metadata := rollbackMetadata{
		Version: i.CurrentVersion,
		GOOS:    runtime.GOOS,
		GOARCH:  runtime.GOARCH,
		Owner:   target.owner,
		Mode:    uint32(info.Mode().Perm()),
		SHA256:  hex.EncodeToString(digest.Sum(nil)),
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		_ = os.Remove(files.stageBin)
		return nil, fmt.Errorf("encode rollback metadata: %w", err)
	}
	files.stageMeta = files.metadata + ".stage"
	if err := writePrivate(files.stageMeta, append(encoded, '\n')); err != nil {
		_ = os.Remove(files.stageBin)
		return nil, fmt.Errorf("write rollback metadata: %w", err)
	}
	files.backupBin = files.binary + ".rollback-old"
	files.backupMeta = files.metadata + ".rollback-old"
	return files, nil
}

func rollbackLocation(target installTarget, current string) (*rollbackFiles, error) {
	base := current
	if target.kind == userInstall {
		if strings.TrimSpace(target.configDir) == "" {
			return nil, fmt.Errorf("user install rollback requires a configuration directory")
		}
		baseDir := filepath.Join(target.configDir, "update", "rollback")
		base = filepath.Join(baseDir, filepath.Base(current))
	}
	return &rollbackFiles{
		binary:   base + ".previous",
		metadata: base + ".previous.json",
		pending:  base + ".update-pending.json",
		dir:      filepath.Dir(base),
		owner:    target.owner,
		mode:     target.mode,
	}, nil
}

func (files *rollbackFiles) promote() error {
	if err := ensureSnapshotPath(files.binary); err != nil {
		return err
	}
	if err := ensureSnapshotPath(files.metadata); err != nil {
		return err
	}
	_, binaryErr := os.Lstat(files.binary)
	_, metadataErr := os.Lstat(files.metadata)
	if binaryErr != nil && !os.IsNotExist(binaryErr) {
		return fmt.Errorf("inspect existing rollback binary: %w", binaryErr)
	}
	if metadataErr != nil && !os.IsNotExist(metadataErr) {
		return fmt.Errorf("inspect existing rollback metadata: %w", metadataErr)
	}
	if binaryErr == nil != (metadataErr == nil) {
		return fmt.Errorf("existing rollback snapshot is incomplete")
	}
	files.hadPrevious = binaryErr == nil
	if files.hadPrevious {
		if err := os.Rename(files.binary, files.backupBin); err != nil {
			return fmt.Errorf("preserve prior rollback binary: %w", err)
		}
		if err := os.Rename(files.metadata, files.backupMeta); err != nil {
			_ = os.Rename(files.backupBin, files.binary)
			return fmt.Errorf("preserve prior rollback metadata: %w", err)
		}
	}
	if err := os.Rename(files.stageBin, files.binary); err != nil {
		_ = files.restorePrevious()
		return fmt.Errorf("publish rollback binary: %w", err)
	}
	files.promoted = true
	if err := os.Rename(files.stageMeta, files.metadata); err != nil {
		_ = files.restorePrevious()
		return fmt.Errorf("publish rollback metadata: %w", err)
	}
	if err := syncDirectory(files.dir); err != nil {
		_ = files.restorePrevious()
		return fmt.Errorf("sync rollback directory: %w", err)
	}
	return nil
}

func (files *rollbackFiles) restorePrevious() error {
	if !files.promoted && !files.hadPrevious {
		return nil
	}
	var failures []error
	if err := os.Remove(files.binary); err != nil && !os.IsNotExist(err) {
		failures = append(failures, err)
	}
	if err := os.Remove(files.metadata); err != nil && !os.IsNotExist(err) {
		failures = append(failures, err)
	}
	if files.hadPrevious {
		if err := os.Rename(files.backupBin, files.binary); err != nil {
			failures = append(failures, err)
		}
		if err := os.Rename(files.backupMeta, files.metadata); err != nil {
			failures = append(failures, err)
		}
	}
	files.promoted = false
	files.hadPrevious = false
	if err := syncDirectory(files.dir); err != nil {
		failures = append(failures, err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("restore previous rollback snapshot: %w", errors.Join(failures...))
	}
	return nil
}

func (files *rollbackFiles) finish() error {
	if files.hadPrevious {
		if err := os.Remove(files.backupBin); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Remove(files.backupMeta); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return syncDirectory(files.dir)
}

func (files *rollbackFiles) cleanupStages() error {
	var failures []error
	for _, path := range []string{files.stageBin, files.stageMeta} {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func readRollbackMetadata(files *rollbackFiles, target installTarget) (rollbackMetadata, error) {
	var metadata rollbackMetadata
	if err := ensureSnapshotPath(files.binary); err != nil {
		return metadata, err
	}
	if err := ensureSnapshotPath(files.metadata); err != nil {
		return metadata, err
	}
	if err := verifyOwnedPrivateFile(files.binary, target.owner); err != nil {
		return metadata, fmt.Errorf("validate rollback binary: %w", err)
	}
	if err := verifyOwnedPrivateFile(files.metadata, target.owner); err != nil {
		return metadata, fmt.Errorf("validate rollback metadata: %w", err)
	}
	data, err := os.ReadFile(files.metadata)
	if err != nil {
		return metadata, fmt.Errorf("read rollback metadata: %w", err)
	}
	if len(data) > 4096 {
		return metadata, fmt.Errorf("rollback metadata exceeds the size limit")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&metadata); err != nil {
		return metadata, fmt.Errorf("decode rollback metadata: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return metadata, fmt.Errorf("rollback metadata contains trailing data")
	}
	if !validUpdateVersion(metadata.Version) || metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.Owner != target.owner || metadata.Mode&^uint32(0o777) != 0 || metadata.Mode == 0 {
		return metadata, fmt.Errorf("rollback metadata does not match this installation")
	}
	if metadata.SHA256 == "" || len(metadata.SHA256) != 64 {
		return metadata, fmt.Errorf("rollback metadata has an invalid digest")
	}
	digest, err := hashFile(files.binary)
	if err != nil {
		return metadata, err
	}
	if !strings.EqualFold(digest, metadata.SHA256) {
		return metadata, fmt.Errorf("rollback binary digest does not match metadata")
	}
	return metadata, nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open file for digest: %w", err)
	}
	defer func() { _ = file.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("hash file: %w", err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func prepareRollbackDirectory(path string, target installTarget) error {
	if target.kind == systemInstall {
		return secureRollbackDirectory(path, target)
	}
	configDir := filepath.Clean(target.configDir)
	if configDir == "." || configDir == "" {
		return fmt.Errorf("user install rollback requires a configuration directory")
	}
	info, err := os.Lstat(configDir)
	if err != nil {
		return fmt.Errorf("inspect configuration directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("configuration directory must be a real directory")
	}
	owner, err := ownerOfPath(configDir)
	if err != nil {
		return err
	}
	if owner != target.owner {
		return fmt.Errorf("configuration directory has an unexpected owner")
	}
	for _, child := range []string{filepath.Join(configDir, "update"), path} {
		if err := os.Mkdir(child, 0o700); err != nil && !os.IsExist(err) {
			return fmt.Errorf("create rollback directory: %w", err)
		}
		if err := secureRollbackDirectory(child, target); err != nil {
			return err
		}
	}
	return nil
}

func ensureSnapshotPath(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	return nil
}
