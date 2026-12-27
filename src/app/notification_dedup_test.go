package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

func TestSchedulerFailureNotificationSuppressesDuplicateEvents(t *testing.T) {
	tests := []struct {
		name  string
		task  string
		setup func(*config.ServerConfig)
		want  string
	}{
		{
			name: "backup event replaces generic scheduler email",
			task: "backup_daily",
			setup: func(cfg *config.ServerConfig) {
				cfg.Server.Notifications.Email.Events.BackupFailed = true
				cfg.Server.Notifications.Email.Events.SchedulerError = true
			},
			want: "backup_failed",
		},
		{
			name: "backup without dedicated event uses generic scheduler email",
			task: "backup_hourly",
			setup: func(cfg *config.ServerConfig) {
				cfg.Server.Notifications.Email.Events.SchedulerError = true
			},
			want: "scheduler_error",
		},
		{
			name: "SSL event replaces generic scheduler email",
			task: "ssl_renewal",
			setup: func(cfg *config.ServerConfig) {
				cfg.Server.Notifications.Email.Events.SSLRenewalFailed = true
				cfg.Server.Notifications.Email.Events.SchedulerError = true
			},
			want: "ssl_renewal_failed",
		},
		{
			name: "SSL without dedicated event uses generic scheduler email",
			task: "ssl_renewal",
			setup: func(cfg *config.ServerConfig) {
				cfg.Server.Notifications.Email.Events.SchedulerError = true
			},
			want: "scheduler_error",
		},
		{
			name:  "ordinary task uses generic scheduler email",
			task:  "token_cleanup",
			setup: func(cfg *config.ServerConfig) { cfg.Server.Notifications.Email.Events.SchedulerError = true },
			want:  "scheduler_error",
		},
		{
			name: "dedicated health checks do not emit generic scheduler email",
			task: "database_check",
			setup: func(cfg *config.ServerConfig) {
				cfg.Server.Notifications.Email.Events.SchedulerError = true
			},
		},
		{
			name: "scheduler email switch disables generic notification",
			task: "token_cleanup",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Server.Notifications.Email.Events.BackupFailed = false
			cfg.Server.Notifications.Email.Events.SSLRenewalFailed = false
			cfg.Server.Notifications.Email.Events.SchedulerError = false
			if test.setup != nil {
				test.setup(cfg)
			}
			if got := schedulerFailureNotification(test.task, cfg); got != test.want {
				t.Fatalf("scheduler failure notification = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSchedulerFailureNotificationContextDetachesOnlyExpiredDeadline(t *testing.T) {
	type contextKey struct{}

	t.Run("expired deadline", func(t *testing.T) {
		parent, cancel := context.WithTimeout(context.WithValue(context.Background(), contextKey{}, "kept"), time.Millisecond)
		defer cancel()
		<-parent.Done()

		got := schedulerFailureNotificationContext(parent)
		if got.Err() != nil {
			t.Fatalf("notification context error = %v, want a live bounded child context", got.Err())
		}
		if _, ok := got.Deadline(); ok {
			t.Fatal("notification context retained the expired run deadline")
		}
		if got.Value(contextKey{}) != "kept" {
			t.Fatal("notification context lost run context values")
		}
	})

	t.Run("task failure before deadline", func(t *testing.T) {
		parent, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if got := schedulerFailureNotificationContext(parent); got != parent {
			t.Fatal("live task context was detached before its deadline")
		}
		if errors.Is(parent.Err(), context.DeadlineExceeded) {
			t.Fatal("test task context expired unexpectedly")
		}
	})
}
