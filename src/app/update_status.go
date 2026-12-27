package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func recordSuccessfulUpdateCheckContext(ctx context.Context, db *database.DB, channel, currentVersion string, release *updatepkg.Release, checkedAt time.Time) error {
	if db == nil {
		return errors.New("database is unavailable for update check state")
	}
	latestVersion := currentVersion
	available := false
	if release != nil {
		latestVersion = release.Tag
		available = true
	}
	return db.SaveUpdateCheckStateContext(ctx, database.UpdateCheckState{
		Channel:        updatepkg.NormalizeBranch(channel),
		CurrentVersion: currentVersion,
		LatestVersion:  latestVersion,
		Available:      available,
		CheckedAt:      checkedAt.UTC(),
	})
}

func recordUpdateCheckAttempt(db *database.DB, channel, currentVersion string, release *updatepkg.Release, checkErr error, checkedAt time.Time) error {
	return recordUpdateCheckAttemptContext(context.Background(), db, channel, currentVersion, release, checkErr, checkedAt)
}

func recordUpdateCheckAttemptContext(ctx context.Context, db *database.DB, channel, currentVersion string, release *updatepkg.Release, checkErr error, checkedAt time.Time) error {
	if checkErr != nil {
		return checkErr
	}
	return recordSuccessfulUpdateCheckContext(ctx, db, channel, currentVersion, release, checkedAt)
}

func persistManualUpdateCheck(cfg *config.ServerConfig, dataDir string, release *updatepkg.Release, checkErr error) error {
	if checkErr != nil {
		return checkErr
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return fmt.Errorf("open database for update check state: %w", err)
	}
	if db == nil {
		return errors.New("database is unavailable for update check state")
	}
	if err := recordUpdateCheckAttempt(db, cfg.Server.Update.Branch, RuntimeVersion, release, nil, time.Now().UTC()); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close database after update check: %w", closeErr))
		}
		return fmt.Errorf("save update check state: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close database after update check: %w", err)
	}
	return nil
}

func printPersistedUpdateStatus(cfg *config.ServerConfig, dataDir, language string) {
	stateLabel := i18n.T(language, "cli.status_update_unknown", nil)
	var state database.UpdateCheckState
	var stateFound bool
	var task database.ScheduledTaskState
	var taskFound bool
	if cfg != nil {
		db, _, err := openMaintenanceDatabase(cfg, dataDir)
		if err != nil {
			log.Printf("WARN could not read persisted update status: %v", err)
		} else if db != nil {
			state, stateFound, err = db.GetUpdateCheckState()
			if err != nil {
				log.Printf("WARN could not read persisted update result: %v", err)
			}
			task, taskFound, err = db.GetScheduledTask("update_check")
			if err != nil {
				log.Printf("WARN could not read scheduled update task status: %v", err)
			}
			if err := db.Close(); err != nil {
				log.Printf("WARN could not close update status database: %v", err)
			}
		}
	}
	now := time.Now().UTC()
	if stateFound && !state.CheckedAt.After(now) && now.Sub(state.CheckedAt) <= 48*time.Hour && state.CurrentVersion == RuntimeVersion {
		if state.Available {
			stateLabel = i18n.T(language, "cli.status_update_available", nil)
		} else {
			stateLabel = i18n.T(language, "cli.status_update_current", nil)
		}
	}
	fmt.Println(i18n.T(language, "cli.status_update_state", map[string]any{"status": stateLabel}))
	if stateFound {
		if state.CheckedAt.After(now) || now.Sub(state.CheckedAt) > 48*time.Hour || state.CurrentVersion != RuntimeVersion {
			fmt.Println(i18n.T(language, "cli.status_update_last_check", map[string]any{"checked_at": i18n.FormatTimeInZone(state.CheckedAt, language, i18n.LocalTimeZone())}))
		} else if state.Available {
			fmt.Println(i18n.T(language, "cli.status_update_latest_version", map[string]any{"version": state.LatestVersion}))
		}
	}
	if taskFound && strings.EqualFold(task.LastStatus, "failed") {
		if stateFound {
			fmt.Println(i18n.T(language, "cli.status_update_last_successful", nil))
		}
		fmt.Println(i18n.T(language, "cli.status_update_task_failed", nil))
	}
}
