package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// BackupTestOptions configures an offline backup verification and extraction pass.
// TempRoot must be a project-scoped temporary directory outside the source tree.
type BackupTestOptions struct {
	Directory              string
	ProjectName            string
	Filename               string
	Password               string
	TempRoot               string
	Limits                 Limits
	DatabaseIntegrityCheck func(context.Context, []byte) error
	ValidateExtracted      func(context.Context, string, map[string][]byte) error
}

// BackupTestResult records one archive checked without modifying live files.
type BackupTestResult struct {
	Filename string
	Manifest Manifest
	Err      error
}

// VerifyBackupSet verifies and extracts the selected full and current rolling
// incrementals using the supplied password. An empty Filename selects the
// latest full and each existing daily/hourly incremental.
func VerifyBackupSet(ctx context.Context, options BackupTestOptions) ([]BackupTestResult, error) {
	if options.ProjectName == "" || !filepath.IsAbs(options.Directory) {
		return nil, errors.New("backup test requires a project name and absolute backup directory")
	}
	if options.TempRoot == "" || !filepath.IsAbs(options.TempRoot) {
		return nil, errors.New("backup test requires an absolute project-scoped temporary directory")
	}
	var selected []string
	if options.Filename != "" {
		if filepath.Base(options.Filename) != options.Filename {
			return nil, errors.New("backup test filename must be a basename")
		}
		selected = append(selected, options.Filename)
	} else {
		latest, err := LatestFullFilename(options.Directory, options.ProjectName)
		if err != nil {
			return nil, err
		}
		if latest == "" {
			return nil, errors.New("no full backup exists to test")
		}
		selected = append(selected, latest)
		for _, stem := range []string{options.ProjectName + "-daily", options.ProjectName + "-hourly"} {
			for _, suffix := range []string{".tar.gz", ".tar.gz.enc"} {
				name := stem + suffix
				info, err := os.Lstat(filepath.Join(options.Directory, name))
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return nil, fmt.Errorf("inspect backup %s: %w", name, err)
				}
				if !info.Mode().IsRegular() {
					return nil, fmt.Errorf("backup %s is not a regular file", name)
				}
				selected = append(selected, name)
			}
		}
	}

	results := make([]BackupTestResult, 0, len(selected))
	for _, name := range selected {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		result := BackupTestResult{Filename: name}
		path := filepath.Join(options.Directory, name)
		manifest, err := Verify(ctx, path, options.Password, options.Limits)
		if err == nil {
			result.Manifest = manifest
			archive, readErr := readBoundedFile(path, normalizedLimits(options.Limits).MaxArchiveSize)
			if readErr != nil {
				err = readErr
			} else {
				payload, decodeErr := decodeArchive(ctx, archive, options.Password, normalizedLimits(options.Limits))
				if decodeErr != nil {
					err = decodeErr
				} else {
					files := payload.files
					if payload.manifest.Type == "incremental" {
						files, _, err = resolveIncremental(ctx, options.Directory, payload, options.Password, normalizedLimits(options.Limits))
					}
					if err == nil {
						if database, ok := files["server.db"]; ok {
							if options.DatabaseIntegrityCheck == nil {
								err = errors.New("backup test containing server.db requires a SQLite integrity checker")
							} else {
								err = options.DatabaseIntegrityCheck(ctx, database)
							}
						}
					}
					if err == nil {
						err = extractForTest(ctx, options, name, files)
					}
				}
			}
		}
		result.Err = err
		results = append(results, result)
	}
	return results, nil
}

func extractForTest(ctx context.Context, options BackupTestOptions, name string, files map[string][]byte) (resultErr error) {
	directory, err := os.MkdirTemp(options.TempRoot, "zipcodes-backup-test-")
	if err != nil {
		return fmt.Errorf("create backup test extraction directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		_ = os.RemoveAll(directory)
		return fmt.Errorf("secure backup test extraction directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(directory); resultErr == nil && err != nil {
			resultErr = fmt.Errorf("remove backup test extraction directory: %w", err)
		}
	}()
	for archivePath, data := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean, err := safeArchivePath(archivePath)
		if err != nil || clean != archivePath {
			return fmt.Errorf("unsafe backup test path %q", archivePath)
		}
		target := filepath.Join(directory, filepath.FromSlash(clean))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("create backup test path: %w", err)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return fmt.Errorf("extract backup test file %s: %w", archivePath, err)
		}
	}
	if options.ValidateExtracted != nil {
		if err := options.ValidateExtracted(ctx, directory, files); err != nil {
			return fmt.Errorf("validate extracted backup %s: %w", name, err)
		}
	}
	return nil
}
