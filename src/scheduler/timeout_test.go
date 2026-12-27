package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestContextTaskReceivesConfiguredDeadline(t *testing.T) {
	s := New()
	s.AddTaskScheduleContext("bounded", time.Hour, time.Now().Add(time.Hour), nil, 20*time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})

	err := s.RunNow("bounded")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunNow error = %v, want context deadline exceeded", err)
	}
	if err.Error() != "task exceeded its 20ms deadline" {
		t.Fatalf("RunNow error = %q, want configured deadline message", err)
	}
}

func TestContextTaskReturningAfterDeadlineFailsTheRun(t *testing.T) {
	s := New()
	s.AddTaskScheduleContext("late", time.Hour, time.Now().Add(time.Hour), nil, 5*time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(time.Millisecond)
		return nil
	})

	err := s.RunNow("late")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunNow error = %v, want context deadline exceeded", err)
	}
	if err.Error() != "task exceeded its 5ms deadline" {
		t.Fatalf("RunNow error = %q, want configured deadline message", err)
	}
}

func TestContextErrorHandlerUsesRemainingTaskDeadline(t *testing.T) {
	s := New()
	deadlineSeen := make(chan time.Time, 1)
	activeContextSeen := make(chan bool, 1)
	s.SetErrorHandlerContext(func(ctx context.Context, _ string, _ error) {
		deadline, ok := ctx.Deadline()
		deadlineSeen <- deadline
		activeContextSeen <- ok && ctx.Err() == nil
	})
	s.AddTaskScheduleContext("failure", time.Hour, time.Now().Add(time.Hour), nil, time.Second, func(context.Context) error {
		return errors.New("temporary failure")
	})
	if err := s.RunNow("failure"); err == nil {
		t.Fatal("RunNow unexpectedly succeeded")
	}
	deadline := <-deadlineSeen
	if remaining := time.Until(deadline); remaining <= 0 || remaining > time.Second {
		t.Fatalf("error callback deadline has %s remaining, want a positive value no greater than one second", remaining)
	}
	if !<-activeContextSeen {
		t.Fatal("error callback received an already-canceled task context")
	}
}

func TestContextRunStartHandlerUsesTaskDeadline(t *testing.T) {
	s := New()
	deadlineSeen := make(chan time.Time, 1)
	s.SetRunStartHandlerContext(func(ctx context.Context, _ string, _ time.Time) error {
		deadline, ok := ctx.Deadline()
		if !ok || ctx.Err() != nil {
			t.Error("run-start handler did not receive an active deadline")
		}
		deadlineSeen <- deadline
		return nil
	})
	s.AddTaskScheduleContext("bounded-start", time.Hour, time.Now().Add(time.Hour), nil, time.Second, func(context.Context) error {
		return nil
	})
	if err := s.RunNow("bounded-start"); err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}
	if remaining := time.Until(<-deadlineSeen); remaining <= 0 || remaining > time.Second {
		t.Fatalf("run-start deadline has %s remaining, want a positive value no greater than one second", remaining)
	}
}

func TestNextRunContextHandlerUsesTaskDeadline(t *testing.T) {
	s := New()
	deadlineSeen := make(chan time.Time, 1)
	activeContextSeen := make(chan bool, 1)
	s.AddTaskScheduleContext("next-run-context", time.Hour, time.Now().Add(time.Hour), nil, time.Second, func(context.Context) error {
		return nil
	})
	s.SetNextRunHandlerContext("next-run-context", func(ctx context.Context, _ time.Time) {
		deadline, ok := ctx.Deadline()
		deadlineSeen <- deadline
		activeContextSeen <- ok && ctx.Err() == nil
	})
	if err := s.RunNow("next-run-context"); err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}
	if remaining := time.Until(<-deadlineSeen); remaining <= 0 || remaining > time.Second {
		t.Fatalf("next-run deadline has %s remaining, want a positive value no greater than one second", remaining)
	}
	if !<-activeContextSeen {
		t.Fatal("next-run handler received an already-canceled task context")
	}
}

func TestStopTimeoutCancelsContextTaskAndPreservesInterruptedState(t *testing.T) {
	s := New()
	s.stopWait = 20 * time.Millisecond
	started := make(chan struct{})
	canceled := make(chan struct{})
	finished := make(chan struct{}, 1)
	s.AddTaskScheduleContext("stalled", time.Hour, time.Now().Add(-time.Second), nil, time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	s.SetRunFinishHandler(func(string, time.Time, time.Time, error) { finished <- struct{}{} })
	finalized := make(chan []string, 1)
	s.SetShutdownTimeoutHandler(func(names []string) error {
		finalized <- append([]string(nil), names...)
		return nil
	})
	s.Start()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scheduled task did not start")
	}
	s.Stop()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("shutdown timeout did not cancel the task context")
	}
	select {
	case names := <-finalized:
		if len(names) != 1 || names[0] != "stalled" {
			t.Fatalf("interrupted task names = %v, want [stalled]", names)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown timeout did not persist interrupted task state")
	}
	select {
	case <-finished:
		t.Fatal("timed-out task overwrote interrupted state with a normal finish")
	case <-time.After(30 * time.Millisecond):
	}
}
