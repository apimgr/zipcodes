package scheduler

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

func TestRetryPolicyExhaustionStartsFreshBudgetOnNextScheduledRun(t *testing.T) {
	base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	task := &Task{
		Interval:    24 * time.Hour,
		RetryOnFail: true,
		RetryDelay:  5 * time.Minute,
	}
	task.NextRunFunc = func(after time.Time) time.Time {
		return after.Add(task.Interval)
	}

	for attempt, delay := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		got := task.nextAfter(base, errors.New("temporary failure"))
		if want := base.Add(delay); !got.Equal(want) {
			t.Fatalf("retry %d next run = %s, want %s", attempt+1, got, want)
		}
	}
	if task.retryCount != 3 {
		t.Fatalf("retry count after retry budget = %d, want 3", task.retryCount)
	}
	if got, want := task.nextAfter(base, errors.New("temporary failure")), base.Add(task.Interval); !got.Equal(want) {
		t.Fatalf("exhausted retry next run = %s, want scheduled run %s", got, want)
	}
	if task.retryCount != 0 {
		t.Fatalf("retry count after exhaustion = %d, want 0", task.retryCount)
	}
	if got, want := task.nextAfter(base.Add(task.Interval), errors.New("temporary failure")), base.Add(task.Interval+5*time.Minute); !got.Equal(want) {
		t.Fatalf("fresh retry budget next run = %s, want %s", got, want)
	}
}

func TestRetryExhaustionIsLoggedOnlyAfterFinalRetry(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	scheduler := New()
	scheduler.AddTaskSchedule("task", time.Hour, time.Now(), nil, func() error {
		return errors.New("temporary failure")
	})
	scheduler.SetRetryPolicy("task", true, 5*time.Minute)
	for attempt := 1; attempt <= 3; attempt++ {
		if err := scheduler.RunNow("task"); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", attempt)
		}
		if strings.Contains(output.String(), "exhausted retries") {
			t.Fatalf("retry exhaustion logged before final attempt %d: %q", attempt, output.String())
		}
	}
	if err := scheduler.RunNow("task"); err == nil {
		t.Fatal("final retry attempt unexpectedly succeeded")
	}
	if count := strings.Count(output.String(), "exhausted retries"); count != 1 {
		t.Fatalf("retry exhaustion log count = %d, output=%q; want exactly one", count, output.String())
	}
}

func TestErrorHandlerRunsOnlyAfterRetryBudgetIsExhausted(t *testing.T) {
	s := New()
	notifications := 0
	s.SetErrorHandler(func(string, error) { notifications++ })
	s.AddTaskScheduleContext("retry-notification", time.Hour, time.Now().Add(time.Hour), nil, time.Second, func(context.Context) error {
		return errors.New("temporary failure")
	})
	s.SetRetryPolicy("retry-notification", true, time.Millisecond)
	for attempt := 1; attempt <= 3; attempt++ {
		if err := s.RunNow("retry-notification"); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", attempt)
		}
		if notifications != 0 {
			t.Fatalf("failure notifications after retry %d = %d, want 0", attempt, notifications)
		}
	}
	if err := s.RunNow("retry-notification"); err == nil {
		t.Fatal("final attempt unexpectedly succeeded")
	}
	if notifications != 1 {
		t.Fatalf("failure notifications after retry exhaustion = %d, want 1", notifications)
	}
}
