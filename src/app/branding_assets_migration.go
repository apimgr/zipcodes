package app

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/apimgr/zipcodes/src/paths"
)

func migrateBrandingAssets(configDir, assetsDir string) error {
	legacyPath := filepath.Join(configDir, "assets")
	legacyInfo, err := os.Lstat(legacyPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect legacy branding assets %s: %w", legacyPath, err)
	}
	legacyLink := legacyInfo.Mode()&os.ModeSymlink != 0
	legacyTarget, err := paths.ResolveAppFileTarget(legacyPath)
	if err != nil {
		return fmt.Errorf("resolve legacy branding assets %s: %w", legacyPath, err)
	}
	legacyInfo, err = os.Stat(legacyTarget)
	if err != nil {
		return fmt.Errorf("inspect legacy branding assets target %s: %w", legacyTarget, err)
	}
	if !legacyInfo.IsDir() {
		return fmt.Errorf("legacy branding assets path %s is not a directory", legacyPath)
	}
	if err := os.MkdirAll(assetsDir, 0o700); err != nil {
		return fmt.Errorf("create branding assets directory %s: %w", assetsDir, err)
	}
	if err := os.Chmod(assetsDir, 0o700); err != nil {
		return fmt.Errorf("secure branding assets directory %s: %w", assetsDir, err)
	}
	entries, err := os.ReadDir(legacyTarget)
	if err != nil {
		return fmt.Errorf("read legacy branding assets %s: %w", legacyTarget, err)
	}
	conflict := false
	for _, entry := range entries {
		legacyFile := filepath.Join(legacyTarget, entry.Name())
		info, err := os.Stat(legacyFile)
		if err != nil {
			return fmt.Errorf("inspect legacy branding asset %s: %w", legacyFile, err)
		}
		if !info.Mode().IsRegular() {
			conflict = true
			continue
		}
		newFile := filepath.Join(assetsDir, entry.Name())
		if _, err := os.Lstat(newFile); err == nil {
			conflict = true
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect branding asset destination %s: %w", newFile, err)
		}
		contents, err := os.ReadFile(legacyFile)
		if err != nil {
			return fmt.Errorf("read legacy branding asset %s: %w", legacyFile, err)
		}
		if err := writeBrandingAssetAtomically(newFile, contents); err != nil {
			if errors.Is(err, os.ErrExist) {
				conflict = true
				continue
			}
			return err
		}
		copied, err := os.ReadFile(newFile)
		if err != nil || !bytes.Equal(copied, contents) {
			return fmt.Errorf("verify migrated branding asset %s: content mismatch", newFile)
		}
	}
	if conflict {
		log.Printf("WARN legacy branding assets remain at %s because one or more destination names already exist or are not regular files", legacyPath)
		return nil
	}
	if legacyLink {
		if err := os.Remove(legacyPath); err != nil {
			return fmt.Errorf("remove migrated legacy branding assets link %s: %w", legacyPath, err)
		}
		return nil
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(legacyTarget, entry.Name())); err != nil {
			return fmt.Errorf("remove migrated branding asset %s: %w", filepath.Join(legacyTarget, entry.Name()), err)
		}
	}
	if err := os.Remove(legacyTarget); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove empty legacy branding assets directory %s: %w", legacyTarget, err)
	}
	return nil
}

func writeBrandingAssetAtomically(path string, contents []byte) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".asset-migration-*")
	if err != nil {
		return fmt.Errorf("stage branding asset %s: %w", path, err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("secure staged branding asset %s: %w", path, err)
	}
	if _, err := temporary.Write(contents); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write staged branding asset %s: %w", path, err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync staged branding asset %s: %w", path, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close staged branding asset %s: %w", path, err)
	}
	if err := os.Link(temporaryPath, path); err != nil {
		return fmt.Errorf("install migrated branding asset %s: %w", path, err)
	}
	if err := os.Remove(temporaryPath); err != nil {
		return fmt.Errorf("remove staged branding asset %s: %w", temporaryPath, err)
	}
	return nil
}
