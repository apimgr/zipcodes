package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/blocklist"
	"github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/scheduler"
)

type fetcherFunc func(context.Context, string) ([]byte, error)

func (fetch fetcherFunc) Fetch(ctx context.Context, target string) ([]byte, error) {
	return fetch(ctx, target)
}

type cacheTestBlocklistFetcher struct{}

func (cacheTestBlocklistFetcher) Fetch(context.Context, string) ([]byte, error) {
	return []byte("203.0.113.10\n"), nil
}

func TestWarmBlocklistCacheWritesMetadataOnly(t *testing.T) {
	store, err := cache.New(config.CacheConfig{Type: "memory"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	manager, err := blocklist.New(t.TempDir(), blocklist.Config{Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := warmBlocklistCache(context.Background(), store, manager); err != nil {
		t.Fatal(err)
	}
	var got blocklist.Summary
	if err := store.Get(context.Background(), "security:blocklist", &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) == 0 || got.TotalRules != 0 {
		t.Fatalf("cached blocklist summary = %+v", got)
	}
}

func TestSuccessfulBlocklistUpdateRefreshesMetadataCache(t *testing.T) {
	store, err := cache.New(config.CacheConfig{Type: "memory"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	manager, err := blocklist.New(t.TempDir(), blocklist.Config{
		Enabled: true, AutoUpdate: true,
		ExtraSources: []blocklist.Source{{ID: "extra", Type: "ip", URL: "https://example.test/list", Enabled: true}},
	}, cacheTestBlocklistFetcher{})
	if err != nil {
		t.Fatal(err)
	}
	if err := updateBlocklistsAndWarm(context.Background(), store, manager); err != nil {
		t.Fatal(err)
	}
	var got blocklist.Summary
	if err := store.Get(context.Background(), "security:blocklist", &got); err != nil {
		t.Fatal(err)
	}
	if got.TotalRules != 2 {
		t.Fatalf("cached blocklist summary after source updates = %+v", got)
	}
}

func TestBlocklistFirstRunDownloadsMissingSourcesWhenAutoUpdateIsDisabled(t *testing.T) {
	var fetches int
	manager, err := blocklist.New(t.TempDir(), blocklist.Config{
		Enabled: true, AutoUpdate: false,
		ExtraSources: []blocklist.Source{{ID: "extra", Type: "ip", URL: "https://example.test/list", Enabled: true}},
	}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		fetches++
		return []byte("203.0.113.10\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.New(config.CacheConfig{Type: "memory"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateBlocklistsAndWarm(context.Background(), store, manager); err != nil {
		t.Fatal(err)
	}
	if fetches == 0 || !manager.Statuses()["extra"].Loaded {
		t.Fatalf("first-run source was not fetched: fetches=%d status=%+v", fetches, manager.Statuses()["extra"])
	}
}

func TestManualBlocklistTaskForcesRefreshWhenAutoUpdateIsDisabled(t *testing.T) {
	var fetches int
	manager, err := blocklist.New(t.TempDir(), blocklist.Config{
		Enabled: true, AutoUpdate: false,
		ExtraSources: []blocklist.Source{{ID: "extra", Type: "ip", URL: "https://example.test/list", Enabled: true}},
	}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		fetches++
		return []byte("203.0.113.10\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.New(config.CacheConfig{Type: "memory"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateBlocklistsAndWarm(context.Background(), store, manager); err != nil {
		t.Fatal(err)
	}
	tasks := scheduler.New()
	tasks.AddTaskScheduleContext("blocklist_update", time.Hour, time.Now(), nil, time.Minute, func(ctx context.Context) error {
		return updateBlocklistsAndWarm(ctx, store, manager, scheduler.IsManualRun(ctx))
	})
	if err := tasks.RunNow("blocklist_update"); err != nil {
		t.Fatal(err)
	}
	if fetches != 4 {
		t.Fatalf("manual update fetches = %d, want both sources refreshed twice", fetches)
	}
}

func TestRegisterSecurityDataTasksPersistsEnabledRetryableTasks(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	dataDir := t.TempDir()
	tasks := scheduler.New()
	RegisterSecurityDataTasks(tasks, db, cfg, dataDir, nil)

	registered := make(map[string]scheduler.Task)
	for _, task := range tasks.GetTasks() {
		registered[task.Name] = task
	}
	for name, want := range map[string]struct {
		schedule   string
		retryDelay time.Duration
	}{
		"blocklist_update": {schedule: "0 4 * * *", retryDelay: time.Hour},
		"cve_update":       {schedule: "0 5 * * *", retryDelay: 5 * time.Minute},
	} {
		task, ok := registered[name]
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if !task.Enabled || !task.RetryOnFail || task.RetryDelay != want.retryDelay {
			t.Errorf("%s retry configuration = enabled:%t retry:%t delay:%s", name, task.Enabled, task.RetryOnFail, task.RetryDelay)
		}
		state, exists, err := db.GetScheduledTask(name)
		if err != nil || !exists {
			t.Fatalf("persisted state for %s = exists:%t err:%v", name, exists, err)
		}
		if state.Schedule != want.schedule || !state.Enabled || state.NextRun.IsZero() {
			t.Errorf("persisted %s state = %+v", name, state)
		}
	}
}

func TestRegisterSecurityDataTasksOmitsDisabledTasks(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["blocklist_update"] = config.ScheduledTaskConfig{Schedule: "0 4 * * *"}
	cfg.Server.Scheduler.Tasks["cve_update"] = config.ScheduledTaskConfig{Schedule: "0 5 * * *"}
	tasks := scheduler.New()
	RegisterSecurityDataTasks(tasks, db, cfg, t.TempDir(), nil)
	if got := tasks.GetTasks(); len(got) != 0 {
		t.Fatalf("disabled security data tasks registered: %+v", got)
	}
	for _, name := range []string{"blocklist_update", "cve_update"} {
		state, exists, err := db.GetScheduledTask(name)
		if err != nil || !exists || state.Enabled {
			t.Errorf("disabled persisted %s state = %+v, exists=%t, err=%v", name, state, exists, err)
		}
	}
}

func TestExternalUpdateRetryStateSurvivesSchedulerRecreation(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.Scheduler.Tasks["test_update"] = config.ScheduledTaskConfig{
		Enabled: true, Schedule: "@every 1h", RetryOnFail: true, RetryDelay: "1m",
	}
	update := func(context.Context) error { return errors.New("temporary failure") }

	first := scheduler.New()
	registerExternalUpdateTask(first, db, cfg, "test_update", "@every 1h", false, update)
	if err := first.RunNow("test_update"); err == nil {
		t.Fatal("first RunNow() error = nil, want update failure")
	}
	assertPersistedRetryWithin(t, db, time.Minute)

	second := scheduler.New()
	registerExternalUpdateTask(second, db, cfg, "test_update", "@every 1h", false, update)
	if err := second.RunNow("test_update"); err == nil {
		t.Fatal("second RunNow() error = nil, want update failure")
	}
	assertPersistedRetryWithin(t, db, 2*time.Minute)
}

func TestExternalUpdateUsesConfiguredTaskDeadline(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		want       time.Duration
	}{
		{name: "configured", configured: "2s", want: 2 * time.Second},
		{name: "default", want: 30 * time.Minute},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db, err := database.Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			cfg := config.DefaultConfig()
			cfg.Server.Scheduler.Tasks["test_update"] = config.ScheduledTaskConfig{
				Enabled: true, Schedule: "@every 1h", Timeout: test.configured,
			}
			var remaining time.Duration
			update := func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					return errors.New("task update context has no deadline")
				}
				remaining = time.Until(deadline)
				return nil
			}

			tasks := scheduler.New()
			registerExternalUpdateTask(tasks, db, cfg, "test_update", "@every 1h", false, update)
			if err := tasks.RunNow("test_update"); err != nil {
				t.Fatal(err)
			}
			if remaining <= test.want/2 || remaining > test.want {
				t.Fatalf("task deadline remaining = %s, want near %s", remaining, test.want)
			}
		})
	}
}

func assertPersistedRetryWithin(t *testing.T, db *database.DB, maximum time.Duration) {
	t.Helper()
	state, exists, err := db.GetScheduledTask("test_update")
	if err != nil || !exists {
		t.Fatalf("persisted task state exists=%t err=%v", exists, err)
	}
	remaining := time.Until(state.NextRun)
	if remaining <= 0 || remaining > maximum {
		t.Fatalf("persisted retry next run = %s from now, want within %s", remaining, maximum)
	}
}
