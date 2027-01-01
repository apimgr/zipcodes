package app

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/blocklist"
	"github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/scheduler"
	"github.com/apimgr/zipcodes/src/server"
	"github.com/apimgr/zipcodes/src/vulnerability"
)

const externalDataMaxAge = 72 * time.Hour

func RegisterSecurityDataTasks(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, dataDir string, srv *server.Server, cacheStores ...cache.Store) *blocklist.Manager {
	return RegisterSecurityDataTasksAtDir(tasks, db, cfg, filepath.Join(dataDir, "security"), srv, cacheStores...)
}

func RegisterSecurityDataTasksAtDir(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string, srv *server.Server, cacheStores ...cache.Store) *blocklist.Manager {
	return RegisterSecurityDataTasksWithPaths(tasks, db, cfg, securityDir, filepath.Join(securityDir, "blocklists"), srv, cacheStores...)
}

func RegisterSecurityDataTasksWithPaths(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir, blocklistsDir string, srv *server.Server, cacheStores ...cache.Store) *blocklist.Manager {
	var cacheStore cache.Store
	if len(cacheStores) > 0 {
		cacheStore = cacheStores[0]
	}
	securityDir = filepath.Clean(securityDir)
	blocklistSources := make([]blocklist.Source, 0, len(cfg.Server.Security.Blocklists.ExtraSources))
	for _, source := range cfg.Server.Security.Blocklists.ExtraSources {
		format := source.Format
		if format == "" {
			format = blocklist.FormatAuto
		}
		blocklistSources = append(blocklistSources, blocklist.Source{ID: source.ID, Type: source.Type, URL: source.URL, Format: format, Enabled: source.Enabled})
	}
	settings := cfg.Server.Security.Blocklists
	trustedRanges := cfg.Server.TrustedProxies.Additional
	if srv != nil {
		trustedRanges = srv.TrustedProxyRanges()
	}
	var blocklists *blocklist.Manager
	var err error
	if strings.TrimSpace(blocklistsDir) != "" {
		blocklists, err = blocklist.NewAtResolvedDir(blocklistsDir, blocklist.Config{
			Enabled: settings.Enabled, AutoUpdate: settings.AutoUpdate, Action: settings.Action,
			RejectMessage: settings.RejectMessage, LogBlocked: settings.LogBlocked,
			ExtraSources: blocklistSources, TrustedRanges: trustedRanges,
		}, nil)
		if err != nil {
			log.Printf("WARN external blocklists are unavailable: %v", err)
			blocklists = nil
		}
	}
	if blocklists != nil {
		blocklists.Load()
		if srv != nil {
			srv.SetBlocklistManager(blocklists)
		}
	}
	blocklistFirstRun := false
	if blocklists != nil {
		for _, status := range blocklists.Statuses() {
			if !status.Loaded {
				blocklistFirstRun = true
				break
			}
		}
	}
	registerExternalUpdateTask(tasks, db, cfg, "blocklist_update", "0 4 * * *", blocklistFirstRun, func(ctx context.Context) error {
		return updateBlocklistsAndWarm(ctx, cacheStore, blocklists, scheduler.IsManualRun(ctx))
	})
	registerCVETasks(tasks, db, cfg, securityDir, srv)
	return blocklists
}

func updateBlocklistsAndWarm(ctx context.Context, store cache.Store, blocklists *blocklist.Manager, force ...bool) error {
	if blocklists == nil {
		return nil
	}
	var updateErrors []error
	updates := blocklists.Update(ctx)
	if len(force) > 0 && force[0] {
		updates = blocklists.UpdateForced(ctx)
	} else if !blocklists.Settings().AutoUpdate {
		updates = blocklists.UpdateMissing(ctx)
	}
	for id, updateErr := range updates {
		if updateErr != nil {
			logSchedulerf("WARN blocklist source %s update failed: %v", id, updateErr)
			updateErrors = append(updateErrors, updateErr)
			continue
		}
		if err := warmBlocklistCache(ctx, store, blocklists); err != nil {
			logSchedulerf("WARN blocklist cache refresh failed: %v", err)
		}
	}
	return errors.Join(updateErrors...)
}

func warmBlocklistCache(ctx context.Context, store cache.Store, blocklists *blocklist.Manager) error {
	if store == nil || blocklists == nil {
		return nil
	}
	return store.Set(ctx, "security:blocklist", blocklists.Summary(), time.Hour)
}

func warmGeoIPCache(ctx context.Context, store cache.Store) error {
	if store == nil {
		return nil
	}
	return store.Set(ctx, "geoip:info", geoip.GetDatabaseInfo(), 7*24*time.Hour)
}

func warmDatasetCaches(ctx context.Context, store cache.Store, blocklists *blocklist.Manager) error {
	if store == nil {
		return nil
	}
	return errors.Join(warmBlocklistCache(ctx, store, blocklists), warmGeoIPCache(ctx, store))
}

func registerCVETasks(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string, srv *server.Server) {
	const name = "cve_update"
	if tasks != nil {
		tasks.RemoveTask(name)
	}
	nvdDir := filepath.Join(securityDir, "cve")
	if srv != nil {
		srv.RegisterDatasetHealthCheck("cve_nvd", func() string { return vulnerability.NVDHealth(nvdDir, time.Now()) })
		if cfg.Data.Trivy.Enabled {
			trivyDir := filepath.Join(securityDir, "trivy")
			srv.RegisterDatasetHealthCheck("trivy_db", func() string { return datasetHealth(trivyDir, time.Now()) })
		}
	}
	firstRun := vulnerability.NVDHealth(nvdDir, time.Now()) == "error"
	if cfg.Data.Trivy.Enabled && datasetHealth(filepath.Join(securityDir, "trivy"), time.Now()) == "error" {
		firstRun = true
	}
	registerExternalUpdateTask(tasks, db, cfg, name, "0 5 * * *", firstRun, func(ctx context.Context) error {
		var updateErrors []error
		if err := vulnerability.UpdateNVD(ctx, securityDir, vulnerability.NVDConfig{
			Source: cfg.Data.NVD.URL,
			Warn: func(count int, firstID string) {
				logSchedulerf("WARN NVD skipped %d CVE record(s) with invalid timestamps; first CVE id: %s", count, firstID)
			},
			WarnFailure: func(err error) {
				logSchedulerf("WARN %v", err)
			},
		}); err != nil {
			updateErrors = append(updateErrors, err)
		}
		if cfg.Data.Trivy.Enabled {
			if _, err := vulnerability.UpdateTrivy(ctx, securityDir, vulnerability.TrivyConfig{Source: cfg.Data.Trivy.URL}); err != nil {
				logSchedulerf("WARN Trivy vulnerability data update failed: %v", err)
				updateErrors = append(updateErrors, err)
			}
		}
		return errors.Join(updateErrors...)
	})
}

func registerExternalUpdateTask(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, name, fallback string, firstRun bool, update func(context.Context) error) {
	if tasks == nil || db == nil || cfg == nil || update == nil {
		return
	}
	tasks.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if task.Schedule == "" {
		task.Schedule = fallback
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule {
		next = state.NextRun
	}
	if firstRun {
		next = now
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, task.Enabled); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	if !task.Enabled {
		return
	}
	timeout := schedulerTaskTimeout(cfg, name)
	tasks.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, timeout, func(ctx context.Context) error {
		started := time.Now()
		updateErr := update(ctx)
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && updateErr == nil {
			updateErr = err
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, updateErr); err != nil && updateErr == nil {
			updateErr = err
		}
		return updateErr
	})
	tasks.SetNextRunHandlerContext(name, func(ctx context.Context, nextRun time.Time) {
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, nextRun, true); err != nil {
			logSchedulerf("WARN could not persist %s next run: %v", name, err)
		}
	})
	delay, _ := time.ParseDuration(task.RetryDelay)
	tasks.SetRetryPolicy(name, task.RetryOnFail, delay)
	if task.RetryOnFail {
		if retryCount, err := db.ConsecutiveScheduledTaskFailures(name, 3); err != nil {
			log.Printf("WARN could not restore %s retry state: %v", name, err)
		} else {
			tasks.SetRetryCount(name, retryCount)
		}
	}
}

func datasetHealth(directory string, now time.Time) string {
	marker, err := vulnerability.LastUpdated(directory)
	if err != nil {
		return "error"
	}
	if now.Sub(marker) > externalDataMaxAge {
		return "degraded"
	}
	return "ok"
}
