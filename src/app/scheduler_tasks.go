package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/backup"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/notification"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	"github.com/shirou/gopsutil/v4/disk"
)

func logSchedulerf(format string, args ...any) {
	log.Printf("Scheduler: "+format, args...)
}

func formatDiskBytes(value uint64) string {
	units := [...]string{"B", "KB", "MB", "GB", "TB", "PB", "EB"}
	size := float64(value)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d %s", value, units[unit])
	}
	return fmt.Sprintf("%.1f %s", size, units[unit])
}

type schedulerNotificationState struct {
	mu                   sync.Mutex
	databaseFailures     int
	databaseFirstFailure time.Time
	databaseLastNotified time.Time
	databaseLastError    string
	diskActive           map[string]bool
	diskLastNotified     map[string]time.Time
	taskFailures         map[string]taskFailureNotificationState
}

type taskFailureNotificationState struct {
	consecutive int
	lastSent    time.Time
}

func (state *schedulerNotificationState) taskFailureNotificationDue(task string, now time.Time) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.taskFailures == nil {
		state.taskFailures = make(map[string]taskFailureNotificationState)
	}
	failure := state.taskFailures[task]
	failure.consecutive++
	minimumFailures := 1
	if task == "geoip_update" || task == "blocklist_update" || task == "cve_update" {
		minimumFailures = 3
	}
	if failure.consecutive < minimumFailures || (!failure.lastSent.IsZero() && now.Before(failure.lastSent.Add(24*time.Hour))) {
		state.taskFailures[task] = failure
		return false
	}
	failure.lastSent = now
	state.taskFailures[task] = failure
	return true
}

func (state *schedulerNotificationState) taskRecovered(task string) {
	state.mu.Lock()
	delete(state.taskFailures, task)
	state.mu.Unlock()
}

func (state *schedulerNotificationState) databaseFailure(started time.Time, threshold int, repeat time.Duration, message string, enabled bool) (time.Time, string, bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.databaseFailures == 0 {
		state.databaseFirstFailure = started
	}
	state.databaseFailures++
	state.databaseLastError = message
	notify := enabled && state.databaseFailures >= threshold && (state.databaseLastNotified.IsZero() || started.Sub(state.databaseLastNotified) >= repeat)
	if notify {
		state.databaseLastNotified = started
	}
	return state.databaseFirstFailure, state.databaseLastError, notify
}

func (state *schedulerNotificationState) databaseRecovered() bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.databaseFailures == 0 {
		return false
	}
	state.databaseFailures = 0
	state.databaseFirstFailure = time.Time{}
	state.databaseLastNotified = time.Time{}
	state.databaseLastError = ""
	return true
}

func (state *schedulerNotificationState) diskNotificationDue(volume string, now time.Time, repeat time.Duration) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.diskActive == nil {
		state.diskActive = make(map[string]bool)
		state.diskLastNotified = make(map[string]time.Time)
	}
	if !state.diskActive[volume] || state.diskLastNotified[volume].IsZero() || now.Sub(state.diskLastNotified[volume]) >= repeat {
		state.diskActive[volume] = true
		state.diskLastNotified[volume] = now
		return true
	}
	return false
}

func (state *schedulerNotificationState) diskRecovered(volume string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.diskActive[volume] {
		return false
	}
	delete(state.diskActive, volume)
	delete(state.diskLastNotified, volume)
	return true
}

func RegisterGeoIPUpdateTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, dataDir string, stateMu *sync.Mutex, forceReschedule ...bool) {
	registerGeoIPUpdateTask(s, db, cfg, filepath.Join(dataDir, "security", "geoip"), stateMu, nil, forceReschedule...)
}

func RegisterGeoIPUpdateTaskWithCache(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, dataDir string, stateMu *sync.Mutex, refreshCache func(context.Context) error, forceReschedule ...bool) {
	registerGeoIPUpdateTask(s, db, cfg, filepath.Join(dataDir, "security", "geoip"), stateMu, refreshCache, forceReschedule...)
}

func RegisterGeoIPUpdateTaskInDir(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, geoipDir string, stateMu *sync.Mutex, refreshCache func(context.Context) error, forceReschedule ...bool) {
	registerGeoIPUpdateTask(s, db, cfg, geoipDir, stateMu, refreshCache, forceReschedule...)
}

func registerGeoIPUpdateTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, geoipDir string, stateMu *sync.Mutex, refreshCache func(context.Context) error, forceReschedule ...bool) {
	const name = "geoip_update"
	if s == nil || db == nil || cfg == nil {
		return
	}
	if stateMu == nil {
		stateMu = &sync.Mutex{}
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "0 3 * * 0"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 7 * 24 * time.Hour
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	enabled := task.Enabled
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	force := len(forceReschedule) > 0 && forceReschedule[0]
	if state, exists, err := db.GetScheduledTask(name); err != nil {
		log.Printf("WARN could not load GeoIP schedule state: %v", err)
	} else if !force && exists && state.Enabled == enabled && state.Schedule == task.Schedule {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, enabled); err != nil {
		log.Printf("WARN could not persist GeoIP schedule: %v", err)
	}
	if !enabled {
		return
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		stateMu.Lock()
		defer stateMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		current := config.Get()
		currentTask := current.Server.Scheduler.Tasks[name]
		if !currentTask.Enabled {
			return nil
		}
		started := time.Now()
		runErr := refreshGeoIPAndWarm(ctx, func(refreshCtx context.Context) error {
			return refreshGeoIPInDirContext(refreshCtx, geoipDir)
		}, refreshCache)
		finished := time.Now()
		currentSchedule := currentTask.Schedule
		if strings.TrimSpace(currentSchedule) == "" {
			currentSchedule = "0 3 * * 0"
		}
		currentInterval := scheduledInterval(currentSchedule)
		if currentInterval <= 0 {
			currentInterval = 7 * 24 * time.Hour
		}
		currentLocation := schedulerLocation(current.Server.Scheduler.Timezone)
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, currentSchedule, schedulerNext(currentSchedule, finished, currentLocation, currentInterval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
	s.SetNextRunHandlerContext(name, func(ctx context.Context, nextRun time.Time) {
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, nextRun, true); err != nil {
			logSchedulerf("WARN could not persist %s next run: %v", name, err)
		}
	})
	delay := parseConfigDuration(task.RetryDelay, time.Hour)
	s.SetRetryPolicy(name, task.RetryOnFail, delay)
	if task.RetryOnFail {
		if retryCount, err := db.ConsecutiveScheduledTaskFailures(name, 3); err != nil {
			log.Printf("WARN could not restore %s retry state: %v", name, err)
		} else {
			s.SetRetryCount(name, retryCount)
		}
	}
}

func refreshGeoIPAndWarm(ctx context.Context, refresh, warm func(context.Context) error) error {
	if refresh == nil {
		return errors.New("GeoIP refresh operation is required")
	}
	if err := refresh(ctx); err != nil {
		return err
	}
	if warm != nil {
		if err := warm(ctx); err != nil {
			logSchedulerf("WARN GeoIP cache refresh failed: %v", err)
		}
	}
	return nil
}

func RegisterPublicIPRefreshTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, refresh func(context.Context) error) {
	const name = "public_ip_refresh"
	if s == nil || db == nil || cfg == nil || refresh == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 12h"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 12 * time.Hour
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Enabled == task.Enabled && state.Schedule == task.Schedule {
		next = state.NextRun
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
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		runErr := refresh(ctx)
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
}

func RegisterDatabaseCheckTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, manager *notification.Manager, states ...*schedulerNotificationState) {
	const name = "database_check"
	if s == nil || db == nil || cfg == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 1m"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = time.Minute
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && state.Enabled == task.Enabled {
		next = state.NextRun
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
	state := &schedulerNotificationState{}
	if len(states) > 0 && states[0] != nil {
		state = states[0]
	}
	repeat := parseConfigDuration(cfg.Server.Notifications.DatabaseError.Repeat, 24*time.Hour)
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		probeErr := runScheduledDatabaseCheck(ctx, db, db.ReportIntegrityFailure)
		current := config.Get()
		if probeErr != nil {
			lastError := RedactNotificationError(probeErr.Error(), current)
			firstFailure, lastError, shouldNotify := state.databaseFailure(started, cfg.Server.Notifications.DatabaseError.Failures, repeat, lastError, cfg.Server.Notifications.DatabaseError.Enabled)
			if shouldNotify {
				logSchedulerf("ERROR scheduled database check failed after %d consecutive failures", state.databaseFailureCount())
				SendOperatorNotificationContext(ctx, manager, current, "database_error", map[string]string{"since": firstFailure.UTC().Format(time.RFC3339), "error": lastError}, 5*time.Second)
			}
		} else if state.databaseRecovered() {
			logSchedulerf("DEBUG database connection recovered")
		}
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && probeErr == nil {
			probeErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, probeErr); err != nil && probeErr == nil {
			probeErr = err
		}
		return probeErr
	})
}

type scheduledDatabaseChecker interface {
	Probe(context.Context) error
	VerifyIntegrity(context.Context) error
}

func runScheduledDatabaseCheck(ctx context.Context, db scheduledDatabaseChecker, reportIntegrityFailure func(error)) error {
	if err := db.Probe(ctx); err != nil {
		return err
	}
	if err := db.VerifyIntegrity(ctx); err != nil {
		integrityErr := fmt.Errorf("database integrity check failed: %w", err)
		if reportIntegrityFailure != nil {
			reportIntegrityFailure(integrityErr)
		}
		return integrityErr
	}
	return nil
}

func RegisterHealthcheckSelfTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, check func(context.Context) error, forceReschedule ...bool) {
	const name = "healthcheck_self"
	if s == nil || db == nil || cfg == nil || check == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 5m"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	force := len(forceReschedule) > 0 && forceReschedule[0]
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && !force {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		runErr := check(ctx)
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
}

func RegisterHealthProbeTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, refresh func(context.Context) error, forceReschedule ...bool) {
	const name = "health_probe"
	if s == nil || db == nil || cfg == nil || refresh == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 30s"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 30 * time.Second
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	force := len(forceReschedule) > 0 && forceReschedule[0]
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && !force {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		runErr := refresh(ctx)
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
}

func RegisterOverlayHealthTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, name, defaultSchedule string, check func(context.Context) error, forceReschedule ...bool) {
	if s == nil || db == nil || cfg == nil || check == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = defaultSchedule
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	force := len(forceReschedule) > 0 && forceReschedule[0]
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && !force {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, schedulerTaskTimeout(cfg, name), func(parent context.Context) error {
		started := time.Now()
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		runErr := check(ctx)
		cancel()
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(parent, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(parent, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
}

func RegisterDiskCheckTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, manager *notification.Manager, dataDir, logsDir, backupDir string, states ...*schedulerNotificationState) {
	const name = "disk_check"
	if s == nil || db == nil || cfg == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 5m"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && state.Enabled == task.Enabled {
		next = state.NextRun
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
	notifyDisk := cfg.Server.Notifications.DiskLow.Enabled
	state := &schedulerNotificationState{}
	if len(states) > 0 && states[0] != nil {
		state = states[0]
	}
	repeat := parseConfigDuration(cfg.Server.Notifications.DiskLow.Repeat, 24*time.Hour)
	diskPaths := []string{dataDir, logsDir, backupDir}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		seen := make(map[string]bool)
		var runErr error
		fallback := filepath.Join(dataDir, "backup")
		fallbackHasBackups, fallbackErr := backup.DirectoryHasBackups(fallback, paths.ProjectName)
		if fallbackErr != nil {
			runErr = fmt.Errorf("inspect fallback backups: %w", fallbackErr)
		} else {
			target, usedFallback, selectErr := backup.SelectBackupDirectory(ctx, dataDir, backupDir, paths.ProjectName)
			if selectErr != nil {
				runErr = fmt.Errorf("check backup directory availability: %w", selectErr)
			} else if usedFallback {
				logSchedulerf("WARN backup directory %s is unavailable; backups remain in fallback %s", backupDir, target)
			} else if _, syncErr := syncFallbackBackups(ctx, dataDir, target); syncErr != nil {
				logSchedulerf("WARN could not sync fallback backups from %s to %s; local copies were retained: %v", fallback, target, syncErr)
			} else if fallbackHasBackups {
				policy := retentionPolicy(config.Get(), target, cfg.Secrets.Backup.Encryption.Password, backupAuditContext(ctx, db, "scheduler"), time.Now())
				if _, err := backup.ApplyRetention(ctx, policy); err != nil {
					runErr = fmt.Errorf("apply retention after fallback sync: %w", err)
				}
			}
		}
		for _, path := range diskPaths {
			if err := ctx.Err(); err != nil {
				runErr = err
				break
			}
			usage, err := disk.Usage(path)
			if err != nil {
				runErr = fmt.Errorf("inspect disk usage for %s: %w", path, err)
				continue
			}
			volume := usage.Path
			if volume == "" {
				volume = filepath.VolumeName(path)
			}
			if seen[volume] {
				continue
			}
			seen[volume] = true
			threshold := float64(config.Get().Server.Notifications.DiskLow.ThresholdPercent)
			if notifyDisk && usage.UsedPercent >= threshold {
				if state.diskNotificationDue(volume, started, repeat) {
					logSchedulerf("WARN disk space low path=%s used_percent=%.1f free_bytes=%d", path, usage.UsedPercent, usage.Free)
					SendOperatorNotificationContext(ctx, manager, config.Get(), "disk_low", map[string]string{"path": path, "used_percent": fmt.Sprintf("%.1f", usage.UsedPercent), "free": formatDiskBytes(usage.Free)}, 5*time.Second)
				}
			} else if notifyDisk && usage.UsedPercent <= threshold-5 && state.diskRecovered(volume) {
				logSchedulerf("DEBUG disk space recovered path=%s used_percent=%.1f", path, usage.UsedPercent)
			}
		}
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil && runErr == nil {
			runErr = err
		}
		return runErr
	})
}

func (state *schedulerNotificationState) databaseFailureCount() int {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.databaseFailures
}

func RegisterIPBlockCleanupTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, forceReschedule ...bool) {
	const name = "ip_block_cleanup"
	if s == nil || db == nil || cfg == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 1m"
	}
	if !task.Enabled {
		log.Printf("WARN scheduler.ip_block_cleanup.enabled cannot be disabled; keeping it enabled")
		task.Enabled = true
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = time.Minute
		task.Schedule = "@every 1m"
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	force := len(forceReschedule) > 0 && forceReschedule[0]
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule && state.Enabled && !force {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		blocks, err := db.CleanupExpiredIPBlocksContext(ctx, time.Now())
		if err != nil {
			return fmt.Errorf("clean expired IP blocks: %w", err)
		}
		var auditErrors []error
		for _, block := range blocks {
			if err := ctx.Err(); err != nil {
				auditErrors = append(auditErrors, err)
				break
			}
			if err := db.RecordAuditEventFromSourceContext(ctx, "security", "security.ip_unblocked", "scheduler", "", "ip", block.IP, map[string]any{"reason": "temporary block expired"}, true); err != nil {
				auditErrors = append(auditErrors, err)
			}
		}
		return errors.Join(auditErrors...)
	})
	s.SetNextRunHandlerContext(name, func(ctx context.Context, nextRun time.Time) {
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, nextRun, true); err != nil {
			logSchedulerf("WARN could not persist %s next run: %v", name, err)
		}
	})
}
