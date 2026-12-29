package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCallbackPanicsDoNotStopSchedulerWork(t *testing.T) {
	s := New()
	runs := make(map[string]int)
	s.SetRunStartHandler(func(name string, _ time.Time) error {
		if name == "start-panic" {
			panic("start callback failure")
		}
		return nil
	})
	s.SetRunFinishHandler(func(name string, _, _ time.Time, _ error) {
		if name == "finish-panic" {
			panic("finish callback failure")
		}
	})
	s.SetErrorHandler(func(name string, _ error) {
		if name == "failure-panic" {
			panic("failure callback failure")
		}
	})

	for _, name := range []string{"start-panic", "finish-panic", "next-panic", "failure-panic", "healthy"} {
		name := name
		var runErr error
		if name == "failure-panic" {
			runErr = errors.New("task failure")
		}
		s.AddTask(name, time.Hour, func() error {
			runs[name]++
			return runErr
		})
	}
	s.SetNextRunHandler("next-panic", func(time.Time) {
		panic("next-run callback failure")
	})

	if err := s.RunNow("start-panic"); err == nil {
		t.Fatal("RunNow(start-panic) unexpectedly succeeded")
	}
	if runs["start-panic"] != 0 {
		t.Fatal("task ran after its start callback panicked")
	}
	for _, name := range []string{"finish-panic", "next-panic", "failure-panic", "healthy"} {
		err := s.RunNow(name)
		if name == "failure-panic" {
			if err == nil {
				t.Fatal("RunNow(failure-panic) unexpectedly succeeded")
			}
		} else if err != nil {
			t.Fatalf("RunNow(%s) error = %v", name, err)
		}
	}
	for _, name := range []string{"finish-panic", "next-panic", "failure-panic", "healthy"} {
		if runs[name] != 1 {
			t.Errorf("task %q ran %d times, want 1", name, runs[name])
		}
	}
}

func TestShutdownTimeoutCallbackPanicDoesNotStopShutdown(t *testing.T) {
	s := New()
	s.stopWait = 5 * time.Millisecond
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	s.SetShutdownTimeoutHandler(func([]string) error {
		panic("shutdown callback failure")
	})
	s.AddTaskScheduleContext("blocked", time.Hour, time.Now().Add(-time.Second), nil, time.Hour, func(context.Context) error {
		close(started)
		<-release
		close(done)
		return nil
	})
	s.Start()
	s.runDueTasks()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("blocking task did not start")
	}

	s.Stop()
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocking task did not finish after release")
	}
}
