package app

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/scheduler"
)

type scheduledDatabaseCheckerStub struct {
	probeErr     error
	integrityErr error
	calls        []string
}

func (stub *scheduledDatabaseCheckerStub) Probe(context.Context) error {
	stub.calls = append(stub.calls, "probe")
	return stub.probeErr
}

func (stub *scheduledDatabaseCheckerStub) VerifyIntegrity(context.Context) error {
	stub.calls = append(stub.calls, "integrity")
	return stub.integrityErr
}

func TestScheduledDatabaseCheckRunsProbeAndIntegrityAndReportsAnomaly(t *testing.T) {
	integrityErr := errors.New("foreign-key check failed")
	checker := &scheduledDatabaseCheckerStub{integrityErr: integrityErr}
	var reported error
	err := runScheduledDatabaseCheck(context.Background(), checker, func(err error) { reported = err })
	if err == nil || !errors.Is(err, integrityErr) {
		t.Fatalf("scheduled database check error = %v, want integrity failure", err)
	}
	if !errors.Is(reported, integrityErr) {
		t.Fatalf("reported maintenance failure = %v, want integrity failure", reported)
	}
	if want := []string{"probe", "integrity"}; !reflect.DeepEqual(checker.calls, want) {
		t.Fatalf("scheduled database checks ran in %v, want %v", checker.calls, want)
	}
}

func TestScheduledDatabaseCheckSkipsIntegrityWhenProbeFails(t *testing.T) {
	probeErr := errors.New("database unavailable")
	checker := &scheduledDatabaseCheckerStub{probeErr: probeErr}
	reported := false
	err := runScheduledDatabaseCheck(context.Background(), checker, func(error) { reported = true })
	if !errors.Is(err, probeErr) {
		t.Fatalf("scheduled database check error = %v, want probe failure", err)
	}
	if reported {
		t.Fatal("connection failure was reported as an integrity anomaly")
	}
	if want := []string{"probe"}; !reflect.DeepEqual(checker.calls, want) {
		t.Fatalf("scheduled database checks ran in %v, want %v", checker.calls, want)
	}
}

func TestTaskFailureNotificationRepeatPolicy(t *testing.T) {
	base := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	state := &schedulerNotificationState{}
	if !state.taskFailureNotificationDue("token_cleanup", base) {
		t.Fatal("first ordinary task failure did not notify")
	}
	if state.taskFailureNotificationDue("token_cleanup", base.Add(23*time.Hour)) {
		t.Fatal("ordinary task failure notified again before 24 hours")
	}
	if !state.taskFailureNotificationDue("token_cleanup", base.Add(24*time.Hour)) {
		t.Fatal("ordinary task failure did not notify after 24 hours")
	}
	state.taskRecovered("token_cleanup")
	if !state.taskFailureNotificationDue("token_cleanup", base.Add(25*time.Hour)) {
		t.Fatal("failure after recovery did not notify immediately")
	}

	dataset := &schedulerNotificationState{}
	for failure := 1; failure <= 2; failure++ {
		if dataset.taskFailureNotificationDue("geoip_update", base.Add(time.Duration(failure)*time.Minute)) {
			t.Fatalf("GeoIP failure %d notified before the third consecutive run", failure)
		}
	}
	if !dataset.taskFailureNotificationDue("geoip_update", base.Add(3*time.Minute)) {
		t.Fatal("third consecutive GeoIP failure did not notify")
	}
	if dataset.taskFailureNotificationDue("geoip_update", base.Add(23*time.Hour)) {
		t.Fatal("GeoIP failure notified again before 24 hours")
	}
	if !dataset.taskFailureNotificationDue("geoip_update", base.Add(24*time.Hour+3*time.Minute)) {
		t.Fatal("continuing GeoIP failure did not notify after 24 hours")
	}
	dataset.taskRecovered("geoip_update")
	if dataset.taskFailureNotificationDue("geoip_update", base.Add(25*time.Hour)) {
		t.Fatal("GeoIP failure after recovery notified before the third consecutive run")
	}
}

func TestGeoIPCacheRefreshRunsOnlyAfterSuccessfulDatasetRefresh(t *testing.T) {
	var warmCalls int
	warm := func(context.Context) error {
		warmCalls++
		return errors.New("optional cache unavailable")
	}
	refresh := func(context.Context) error { return nil }
	if err := refreshGeoIPAndWarm(context.Background(), refresh, warm); err != nil {
		t.Fatalf("successful GeoIP refresh returned cache error: %v", err)
	}
	if warmCalls != 1 {
		t.Fatalf("cache warm calls after successful refresh = %d, want 1", warmCalls)
	}
	refreshErr := errors.New("GeoIP update failed")
	if err := refreshGeoIPAndWarm(context.Background(), func(context.Context) error { return refreshErr }, warm); !errors.Is(err, refreshErr) {
		t.Fatalf("failed GeoIP refresh error = %v, want %v", err, refreshErr)
	}
	if warmCalls != 1 {
		t.Fatalf("cache warm calls after failed refresh = %d, want 1", warmCalls)
	}
}

func TestDiskLowNotificationCadenceIsPerVolume(t *testing.T) {
	state := &schedulerNotificationState{}
	start := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	repeat := 24 * time.Hour

	if !state.diskNotificationDue("/dev/data", start, repeat) {
		t.Fatal("first threshold crossing did not notify")
	}
	if state.diskNotificationDue("/dev/data", start.Add(time.Hour), repeat) {
		t.Fatal("repeated check notified before the repeat interval")
	}
	if !state.diskNotificationDue("/dev/logs", start.Add(time.Hour), repeat) {
		t.Fatal("a second volume did not notify independently")
	}
	if !state.diskNotificationDue("/dev/data", start.Add(repeat), repeat) {
		t.Fatal("volume did not notify when the repeat interval elapsed")
	}
}

func TestSchedulerTaskTimeoutUsesHalfIntervalDefault(t *testing.T) {
	cfg := config.DefaultConfig()
	tests := []struct {
		name     string
		schedule string
		explicit string
		want     time.Duration
	}{
		{name: "health probe", schedule: "@every 30s", want: 15 * time.Second},
		{name: "token cleanup", schedule: "@every 15m", want: 7*time.Minute + 30*time.Second},
		{name: "daily task", schedule: "0 2 * * *", want: time.Hour},
		{name: "minimum timeout", schedule: "@every 10s", want: 10 * time.Second},
		{name: "explicit timeout", schedule: "@every 30s", explicit: "45s", want: 45 * time.Second},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg.Server.Scheduler.Tasks[test.name] = config.ScheduledTaskConfig{Schedule: test.schedule, Timeout: test.explicit}
			if got := schedulerTaskTimeout(cfg, test.name); got != test.want {
				t.Fatalf("schedulerTaskTimeout() = %s, want %s", got, test.want)
			}
		})
	}
}

func TestFormatDiskBytesForNotification(t *testing.T) {
	tests := []struct {
		bytes uint64
		want  string
	}{
		{bytes: 0, want: "0 B"},
		{bytes: 1023, want: "1023 B"},
		{bytes: 1024, want: "1.0 KB"},
		{bytes: 1536, want: "1.5 KB"},
		{bytes: 1024 * 1024, want: "1.0 MB"},
	}
	for _, test := range tests {
		if got := formatDiskBytes(test.bytes); got != test.want {
			t.Errorf("formatDiskBytes(%d) = %q, want %q", test.bytes, got, test.want)
		}
	}
}

func TestSchedulerNotificationStateSurvivesTaskRegistration(t *testing.T) {
	state := &schedulerNotificationState{}
	start := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	repeat := 24 * time.Hour

	first, message, notify := state.databaseFailure(start, 1, repeat, "first failure", true)
	if !notify || !first.Equal(start) || message != "first failure" {
		t.Fatalf("initial database failure = (%s, %q, %t)", first, message, notify)
	}
	first, message, notify = state.databaseFailure(start.Add(time.Minute), 1, repeat, "still failing", true)
	if notify || !first.Equal(start) || message != "still failing" {
		t.Fatalf("re-registered database failure = (%s, %q, %t)", first, message, notify)
	}
	if !state.databaseRecovered() {
		t.Fatal("database recovery did not clear failure state")
	}
	first, _, notify = state.databaseFailure(start.Add(2*time.Minute), 1, repeat, "new failure", true)
	if !notify || !first.Equal(start.Add(2*time.Minute)) {
		t.Fatalf("post-recovery database failure = (%s, %t)", first, notify)
	}

	if !state.diskNotificationDue("/dev/data", start, repeat) {
		t.Fatal("first disk threshold crossing did not notify")
	}
	if state.diskNotificationDue("/dev/data", start.Add(time.Minute), repeat) {
		t.Fatal("disk repeat window reset across task registration")
	}
	if !state.diskRecovered("/dev/data") || !state.diskNotificationDue("/dev/data", start.Add(2*time.Minute), repeat) {
		t.Fatal("disk recovery did not reset per-volume notification state")
	}
}

func TestDisabledDatabaseErrorNotificationsRetainFailureStateWithoutNotifying(t *testing.T) {
	state := &schedulerNotificationState{}
	started := time.Now().UTC()
	first, message, notify := state.databaseFailure(started, 1, time.Hour, "database unavailable", false)
	if notify || !first.Equal(started) || message != "database unavailable" {
		t.Fatalf("disabled notification failure state = (%s, %q, %t)", first, message, notify)
	}
	if state.databaseFailureCount() != 1 || !state.databaseLastNotified.IsZero() {
		t.Fatalf("disabled notification state = failures %d, last_notified %s", state.databaseFailureCount(), state.databaseLastNotified)
	}
}

func TestDatabaseNotificationRepeatSurvivesTaskReregistration(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["database_check"] = config.ScheduledTaskConfig{Enabled: true, Schedule: "@every 1m"}
	cfg.Server.Notifications.DatabaseError.Repeat = "24h"
	state := &schedulerNotificationState{}
	threshold := config.Get().Server.Notifications.DatabaseError.Failures
	if threshold < 1 {
		threshold = 1
	}

	var notifiedAt time.Time
	for attempt := 0; attempt <= threshold; attempt++ {
		registered := scheduler.New()
		RegisterDatabaseCheckTask(registered, db, cfg, nil, state)
		if err := registered.RunNow("database_check"); err == nil {
			t.Fatal("closed database probe unexpectedly succeeded")
		}
		if !state.databaseLastNotified.IsZero() && notifiedAt.IsZero() {
			notifiedAt = state.databaseLastNotified
		} else if !notifiedAt.IsZero() && !state.databaseLastNotified.Equal(notifiedAt) {
			t.Fatalf("notification repeat window reset during re-registration: first=%s second=%s", notifiedAt, state.databaseLastNotified)
		}
	}
	if state.databaseFailureCount() != threshold+1 {
		t.Fatalf("consecutive database failures = %d, want %d", state.databaseFailureCount(), threshold+1)
	}
	if notifiedAt.IsZero() || state.databaseFirstFailure.IsZero() {
		t.Fatalf("database notification state was not retained: first=%s notified=%s", state.databaseFirstFailure, notifiedAt)
	}
}

func TestIPBlockCleanupTaskRemovesExpiredBlocksAndCannotBeDisabled(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().Add(-2 * time.Hour)
	if _, err := db.AddTemporaryIPBlock("198.51.100.44", "request flood", now, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["ip_block_cleanup"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "@every 1m"}
	registered := scheduler.New()
	RegisterIPBlockCleanupTask(registered, db, cfg)
	tasks := registered.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "ip_block_cleanup" || !tasks[0].Enabled {
		t.Fatalf("IP block cleanup registration = %+v", tasks)
	}
	if err := registered.RunNow("ip_block_cleanup"); err != nil {
		t.Fatal(err)
	}
	if removed, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil || removed != 0 {
		t.Fatalf("expired block rows remained removed=%d err=%v", removed, err)
	}
}

func TestGeoIPUpdateTaskCanBeDisabledWithoutDisablingLookups(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["geoip_update"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "@every 1m"}
	registered := scheduler.New()
	RegisterGeoIPUpdateTask(registered, db, cfg, t.TempDir(), &sync.Mutex{})
	for _, task := range registered.GetTasks() {
		if task.Name == "geoip_update" {
			t.Fatal("geoip_update was registered while its refresh task is disabled")
		}
	}
	state, exists, err := db.GetScheduledTask("geoip_update")
	if err != nil {
		t.Fatal(err)
	}
	if !exists || state.Enabled {
		t.Fatalf("persisted GeoIP task = %+v, exists %t; want a disabled schedule", state, exists)
	}
}

func TestGeoIPUpdateTaskUsesConfiguredRetryPolicy(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["geoip_update"] = config.ScheduledTaskConfig{
		Enabled: true, Schedule: "0 3 * * 0", RetryOnFail: true, RetryDelay: "2h",
	}
	registered := scheduler.New()
	RegisterGeoIPUpdateTask(registered, db, cfg, t.TempDir(), &sync.Mutex{})

	tasks := registered.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "geoip_update" {
		t.Fatalf("registered GeoIP tasks = %+v", tasks)
	}
	if !tasks[0].RetryOnFail || tasks[0].RetryDelay != 2*time.Hour || tasks[0].OnNextRunContext == nil {
		t.Fatalf("GeoIP retry configuration = enabled:%t delay:%s persisted_next_run:%t", tasks[0].RetryOnFail, tasks[0].RetryDelay, tasks[0].OnNextRunContext != nil)
	}
}

func TestPublicIPRefreshTaskRunsAndCanBeDisabled(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	registered := scheduler.New()
	refreshes := 0
	RegisterPublicIPRefreshTask(registered, db, cfg, func(context.Context) error {
		refreshes++
		return nil
	})
	tasks := registered.GetTasks()
	if len(tasks) != 1 || tasks[0].Name != "public_ip_refresh" || !tasks[0].Enabled || tasks[0].Interval != 12*time.Hour {
		t.Fatalf("public IP refresh registration = %+v", tasks)
	}
	if err := registered.RunNow("public_ip_refresh"); err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 {
		t.Fatalf("public IP refresh count = %d, want 1", refreshes)
	}
	state, exists, err := db.GetScheduledTask("public_ip_refresh")
	if err != nil || !exists || !state.Enabled || state.Schedule != "@every 12h" {
		t.Fatalf("persisted public IP refresh state = %+v, exists=%t, err=%v", state, exists, err)
	}

	cfg.Server.Scheduler.Tasks["public_ip_refresh"] = config.ScheduledTaskConfig{Enabled: false, Schedule: "@every 6h"}
	RegisterPublicIPRefreshTask(registered, db, cfg, func(context.Context) error {
		refreshes++
		return nil
	})
	if tasks := registered.GetTasks(); len(tasks) != 0 {
		t.Fatalf("disabled public IP refresh task remained registered: %+v", tasks)
	}
	state, exists, err = db.GetScheduledTask("public_ip_refresh")
	if err != nil || !exists || state.Enabled || state.Schedule != "@every 6h" {
		t.Fatalf("persisted disabled public IP refresh state = %+v, exists=%t, err=%v", state, exists, err)
	}
}

func TestPublicIPRefreshTaskRespectsCatchUpWindowForOrdinaryMissedRuns(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.CatchUpWindow = "1h"
	oldRun := time.Now().Add(-24 * time.Hour)
	if err := db.SaveScheduledTaskWithSchedule("public_ip_refresh", "@every 12h", oldRun, true); err != nil {
		t.Fatal(err)
	}

	registered := scheduler.New()
	RegisterPublicIPRefreshTask(registered, db, cfg, func(context.Context) error { return nil })
	tasks := registered.GetTasks()
	if len(tasks) != 1 || !tasks[0].NextRun.After(time.Now()) {
		t.Fatalf("ordinary missed task was not deferred past catch-up window: %+v", tasks)
	}
}

func TestHealthTaskTimezoneReloadRecomputesPersistedCronRun(t *testing.T) {
	const schedule = "0 9 * * *"
	registrations := []struct {
		name     string
		register func(*scheduler.Scheduler, *database.DB, *config.ServerConfig)
	}{
		{
			name: "healthcheck_self",
			register: func(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
				RegisterHealthcheckSelfTask(tasks, db, cfg, func(context.Context) error { return nil }, true)
			},
		},
		{
			name: "health_probe",
			register: func(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
				RegisterHealthProbeTask(tasks, db, cfg, func(context.Context) error { return nil }, true)
			},
		},
		{
			name: "tor_health",
			register: func(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
				RegisterOverlayHealthTask(tasks, db, cfg, "tor_health", "@every 10m", func(context.Context) error { return nil }, true)
			},
		},
		{
			name: "ip_block_cleanup",
			register: func(tasks *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
				RegisterIPBlockCleanupTask(tasks, db, cfg, true)
			},
		},
	}

	for _, registration := range registrations {
		t.Run(registration.name, func(t *testing.T) {
			db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			cfg := config.DefaultConfig()
			cfg.Server.Scheduler.Timezone = "America/Los_Angeles"
			task := cfg.Server.Scheduler.Tasks[registration.name]
			task.Schedule = schedule
			task.Enabled = true
			cfg.Server.Scheduler.Tasks[registration.name] = task
			if err := db.SaveScheduledTaskWithSchedule(registration.name, schedule, time.Now().Add(90*time.Minute), true); err != nil {
				t.Fatal(err)
			}

			registered := scheduler.New()
			registration.register(registered, db, cfg)

			want, err := scheduler.NextRun(schedule, time.Now(), schedulerLocation(cfg.Server.Scheduler.Timezone))
			if err != nil {
				t.Fatal(err)
			}
			state, exists, err := db.GetScheduledTask(registration.name)
			if err != nil || !exists {
				t.Fatalf("persisted task state = %+v, exists=%t, err=%v", state, exists, err)
			}
			if state.NextRun.Unix() != want.Unix() {
				t.Fatalf("persisted next run = %s, want recomputed timezone run %s", state.NextRun, want)
			}
		})
	}
}
