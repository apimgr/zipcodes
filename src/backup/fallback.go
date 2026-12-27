package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const directoryStateName = "backup.state"

type DirectoryState struct {
	Primary     string   `json:"primary"`
	WrittenDirs []string `json:"written_dirs"`
}

func ReadDirectoryState(dataDir string) (DirectoryState, error) {
	path := filepath.Join(dataDir, directoryStateName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return DirectoryState{}, nil
	}
	if err != nil {
		return DirectoryState{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return DirectoryState{}, fmt.Errorf("backup state %s is not a private regular file", path)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return DirectoryState{}, err
	}
	var state DirectoryState
	if err := json.Unmarshal(contents, &state); err != nil {
		return DirectoryState{}, fmt.Errorf("decode backup state: %w", err)
	}
	if state.Primary != "" && !filepath.IsAbs(state.Primary) {
		return DirectoryState{}, errors.New("backup state primary path is not absolute")
	}
	for _, path := range state.WrittenDirs {
		if !filepath.IsAbs(path) {
			return DirectoryState{}, errors.New("backup state written directory is not absolute")
		}
	}
	return state, nil
}

func WriteDirectoryState(dataDir string, state DirectoryState) error {
	if state.Primary != "" && !filepath.IsAbs(state.Primary) {
		return errors.New("backup state primary path must be absolute")
	}
	for _, path := range state.WrittenDirs {
		if !filepath.IsAbs(path) {
			return errors.New("backup state written directory must be absolute")
		}
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	contents, err := json.Marshal(state)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".backup-state-*.tmp")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(append(contents, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, filepath.Join(dataDir, directoryStateName)); err != nil {
		return err
	}
	return syncDirectory(dataDir)
}

func ResolvePrimaryDirectory(dataDir, candidate string, explicit bool) (string, error) {
	candidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}
	if explicit {
		return filepath.Clean(candidate), nil
	}
	state, err := ReadDirectoryState(dataDir)
	if err != nil {
		return "", err
	}
	if state.Primary != "" {
		return filepath.Clean(state.Primary), nil
	}
	return filepath.Clean(candidate), nil
}

func SelectBackupDirectory(ctx context.Context, dataDir, primary, projectName string) (string, bool, error) {
	primary, err := filepath.Abs(primary)
	if err != nil {
		return "", false, err
	}
	fallback, err := filepath.Abs(filepath.Join(dataDir, "backup"))
	if err != nil {
		return "", false, err
	}
	if filepath.Clean(primary) == filepath.Clean(fallback) {
		if err := probeDirectoryWithin(ctx, fallback, false, ""); err != nil {
			return "", false, fmt.Errorf("backup directory %s is unavailable: %w", fallback, err)
		}
		return fallback, false, nil
	}
	state, err := ReadDirectoryState(dataDir)
	if err != nil {
		return "", false, err
	}
	if err := probeDirectoryWithin(ctx, primary, hasDirectory(state.WrittenDirs, primary), projectName); err == nil {
		return primary, false, nil
	}
	if err := probeDirectoryWithin(ctx, fallback, hasDirectory(state.WrittenDirs, fallback), projectName); err != nil {
		return "", false, fmt.Errorf("backup directories %s and %s are unavailable: %w", primary, fallback, err)
	}
	return fallback, true, nil
}

func probeDirectoryWithin(parent context.Context, directory string, requireMarker bool, projectName string) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- ProbeDirectory(ctx, directory, requireMarker, projectName) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return fmt.Errorf("backup directory probe exceeded 30 seconds: %w", ctx.Err())
	}
}

func ProbeDirectory(ctx context.Context, directory string, requireMarker bool, projectName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if requireMarker {
		marker := filepath.Join(directory, "."+projectName+"-backup")
		info, err := os.Lstat(marker)
		if err != nil {
			return fmt.Errorf("backup marker %s is unavailable: %w", marker, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup marker %s is not a regular file", marker)
		}
	}
	file, err := os.CreateTemp(directory, ".backup-probe-*.tmp")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := file.Write([]byte("backup directory probe\n")); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func RecordBackupDirectory(dataDir, primary, written, projectName string) error {
	state, err := ReadDirectoryState(dataDir)
	if err != nil {
		return err
	}
	primary, err = filepath.Abs(primary)
	if err != nil {
		return err
	}
	written, err = filepath.Abs(written)
	if err != nil {
		return err
	}
	if state.Primary == "" {
		state.Primary = filepath.Clean(primary)
	}
	if !hasDirectory(state.WrittenDirs, written) {
		state.WrittenDirs = append(state.WrittenDirs, filepath.Clean(written))
		sort.Strings(state.WrittenDirs)
	}
	marker := filepath.Join(written, "."+projectName+"-backup")
	if _, err := os.Lstat(marker); errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			return createErr
		}
		if syncErr := file.Sync(); syncErr != nil {
			_ = file.Close()
			return syncErr
		}
		if closeErr := file.Close(); closeErr != nil {
			return closeErr
		}
	} else if err != nil {
		return err
	} else {
		info, statErr := os.Lstat(marker)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup marker %s is not a regular file", marker)
		}
	}
	return WriteDirectoryState(dataDir, state)
}

func SyncFallbackBackups(ctx context.Context, fallback, primary, projectName string) (int, error) {
	entries, err := os.ReadDir(fallback)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(primary, 0o700); err != nil {
		return 0, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !isBackupArtifact(entry.Name(), projectName) {
			continue
		}
		info, err := os.Lstat(filepath.Join(fallback, entry.Name()))
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		iFull, jFull := strings.HasPrefix(names[i], projectName+"_backup_"), strings.HasPrefix(names[j], projectName+"_backup_")
		if iFull != jFull {
			return iFull
		}
		return names[i] < names[j]
	})
	copied := 0
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return copied, err
		}
		source := filepath.Join(fallback, name)
		destination := filepath.Join(primary, name)
		sourceInfo, err := os.Lstat(source)
		if err != nil {
			return copied, err
		}
		if destinationInfo, statErr := os.Lstat(destination); statErr == nil {
			if !destinationInfo.Mode().IsRegular() {
				return copied, fmt.Errorf("backup destination %s is not a regular file", destination)
			}
			if !sourceInfo.ModTime().After(destinationInfo.ModTime()) {
				if err := os.Remove(source); err != nil {
					return copied, err
				}
				continue
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return copied, statErr
		}
		if err := copyVerified(ctx, source, destination, sourceInfo.ModTime()); err != nil {
			return copied, fmt.Errorf("sync backup %s: %w", name, err)
		}
		if err := os.Remove(source); err != nil {
			return copied, fmt.Errorf("remove synced fallback backup %s: %w", name, err)
		}
		copied++
	}
	return copied, nil
}

func DirectoryHasBackups(directory, projectName string) (bool, error) {
	return directoryHasBackup(directory, projectName)
}

func copyVerified(ctx context.Context, source, destination string, modified time.Time) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.CreateTemp(filepath.Dir(destination), ".backup-sync-*.tmp")
	if err != nil {
		return err
	}
	temporary := output.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := output.Chmod(0o600); err != nil {
		_ = output.Close()
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if err := os.Chtimes(temporary, modified, modified); err != nil {
		return err
	}
	sourceHash, err := fileSHA256(source)
	if err != nil {
		return err
	}
	temporaryHash, err := fileSHA256(temporary)
	if err != nil {
		return err
	}
	if sourceHash != temporaryHash {
		return errors.New("backup copy checksum did not match source")
	}
	if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(temporary, destination); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func directoryHasBackup(directory, projectName string) (bool, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && isBackupArtifact(entry.Name(), projectName) {
			return true, nil
		}
	}
	return false, nil
}

func isBackupArtifact(name, projectName string) bool {
	extension := strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc")
	if !extension {
		return false
	}
	return strings.HasPrefix(name, projectName+"_backup_") || name == projectName+"-daily.tar.gz" || name == projectName+"-daily.tar.gz.enc" || name == projectName+"-hourly.tar.gz" || name == projectName+"-hourly.tar.gz.enc"
}

func hasDirectory(directories []string, path string) bool {
	for _, directory := range directories {
		if filepath.Clean(directory) == filepath.Clean(path) {
			return true
		}
	}
	return false
}

func syncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}
