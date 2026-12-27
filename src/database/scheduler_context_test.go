package database

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestScheduledTaskWritesRespectCallerCancellation(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("cancelled-task", "@every 1m", now, true); err != nil {
		t.Fatal(err)
	}
	started := now.Add(time.Second)
	if acquired, err := db.BeginScheduledTaskRunContext(context.Background(), "cancelled-task", "node:test", started, time.Minute); err != nil || !acquired {
		t.Fatalf("BeginScheduledTaskRunContext() = acquired %t, err %v", acquired, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.ExportAppSecretsContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ExportAppSecretsContext() error = %v, want context.Canceled", err)
	}
	if err := db.SaveScheduledTaskWithScheduleContext(ctx, "cancelled-task", "@every 2m", now.Add(time.Minute), true); !errors.Is(err, context.Canceled) {
		t.Fatalf("SaveScheduledTaskWithScheduleContext() error = %v, want context.Canceled", err)
	}
	if err := db.RecordScheduledTaskRunContext(ctx, "cancelled-task", started, started.Add(time.Second), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("RecordScheduledTaskRunContext() error = %v, want context.Canceled", err)
	}

	state, exists, err := db.GetScheduledTask("cancelled-task")
	if err != nil || !exists || state.Schedule != "@every 1m" || state.LastStatus != "running" {
		t.Fatalf("cancelled task state = %#v, exists=%t, err=%v", state, exists, err)
	}
}
