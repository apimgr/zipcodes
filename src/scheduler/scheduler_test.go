package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestTaskLifecycle(t *testing.T) {
	s := New()
	called := false
	s.AddTask("task", time.Hour, func() error { called = true; return nil })
	if got := s.GetTasks(); len(got) != 1 || !got[0].Enabled {
		t.Fatalf("tasks = %#v", got)
	}
	if err := s.RunNow("missing"); err == nil {
		t.Fatal("missing task unexpectedly ran")
	}
	if err := s.RunNow("task"); err != nil || !called {
		t.Fatalf("RunNow: called=%t err=%v", called, err)
	}
	s.DisableTask("task")
	if s.GetTasks()[0].Enabled {
		t.Fatal("task remained enabled")
	}
	if err := s.RunNow("task"); err == nil {
		t.Fatal("disabled task unexpectedly ran")
	}
	s.EnableTask("task")
	if !s.GetTasks()[0].Enabled {
		t.Fatal("task remained disabled")
	}
	s.RemoveTask("task")
	if len(s.GetTasks()) != 0 {
		t.Fatal("task was not removed")
	}
	s.Start()
	s.Start()
	s.Stop()
	s.Stop()
}

func TestRunNowMarksTaskContextAsManual(t *testing.T) {
	s := New()
	manual := false
	s.AddTaskScheduleContext("manual", time.Hour, time.Now(), nil, time.Minute, func(ctx context.Context) error {
		manual = IsManualRun(ctx)
		return nil
	})
	if err := s.RunNow("manual"); err != nil {
		t.Fatal(err)
	}
	if !manual {
		t.Fatal("RunNow task context was not marked manual")
	}
	if IsManualRun(context.Background()) {
		t.Fatal("background task context was incorrectly marked manual")
	}
}

func TestDueOccurrenceWhileTaskIsInFlightIsRecordedOnceAndAdvanced(t *testing.T) {
	s := New()
	skipped := make(chan time.Time, 2)
	s.SetSkippedRunHandlerContext(func(_ context.Context, name string, at time.Time) error {
		if name != "overlap" {
			t.Errorf("skipped task name = %q, want overlap", name)
		}
		skipped <- at
		return nil
	})
	s.AddTaskScheduleContext("overlap", time.Minute, time.Now().Add(-time.Second), func(after time.Time) time.Time {
		return after.Add(time.Minute)
	}, time.Minute, func(context.Context) error {
		t.Fatal("overlapping occurrence started another task run")
		return nil
	})
	s.mu.Lock()
	s.inFlight["overlap"] = true
	firstDue := s.tasks["overlap"].NextRun
	s.mu.Unlock()
	s.runDueTasks()
	select {
	case got := <-skipped:
		if !got.Equal(firstDue) {
			t.Fatalf("skipped occurrence = %s, want %s", got, firstDue)
		}
	case <-time.After(time.Second):
		t.Fatal("overlapping due occurrence was not recorded")
	}
	s.runDueTasks()
	select {
	case got := <-skipped:
		t.Fatalf("same occurrence was recorded more than once: %s", got)
	case <-time.After(20 * time.Millisecond):
	}
	s.mu.RLock()
	next := s.tasks["overlap"].overlapNextRun
	s.mu.RUnlock()
	if !next.After(time.Now()) {
		t.Fatalf("next occurrence was not advanced: %s", next)
	}
}

func TestGetTasksReturnsNamesInStableOrder(t *testing.T) {
	s := New()
	s.AddTask("zeta", time.Hour, func() error { return nil })
	s.AddTask("alpha", time.Hour, func() error { return nil })
	s.AddTask("middle", time.Hour, func() error { return nil })

	tasks := s.GetTasks()
	if len(tasks) != 3 {
		t.Fatalf("GetTasks() returned %d tasks, want 3", len(tasks))
	}
	for index, want := range []string{"alpha", "middle", "zeta"} {
		if tasks[index].Name != want {
			t.Fatalf("GetTasks()[%d].Name = %q, want %q", index, tasks[index].Name, want)
		}
	}
}

func TestDueTasksAndIntervals(t *testing.T) {
	s := New()
	done := make(chan struct{}, 1)
	s.AddTask("ok", time.Second, func() error { done <- struct{}{}; return nil })
	s.AddTask("bad", time.Second, func() error { return errors.New("expected") })
	s.AddTask("disabled", time.Second, func() error { t.Error("disabled task ran"); return nil })
	s.DisableTask("disabled")
	s.mu.Lock()
	for _, task := range s.tasks {
		task.NextRun = time.Now().Add(-time.Second)
	}
	s.mu.Unlock()
	s.runDueTasks()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("due task did not run")
	}

	for input, want := range map[string]time.Duration{"minutely": time.Minute, "hourly": time.Hour, "daily": 24 * time.Hour, "weekly": 7 * 24 * time.Hour, "monthly": 30 * 24 * time.Hour, "2h": 2 * time.Hour, "invalid": 24 * time.Hour} {
		if got := ParseInterval(input); got != want {
			t.Errorf("ParseInterval(%q) = %s, want %s", input, got, want)
		}
	}
}

func TestRunNowReportsTaskFailures(t *testing.T) {
	s := New()
	wantErr := errors.New("expected failure")
	reported := make(chan struct {
		name string
		err  error
	}, 1)
	s.SetErrorHandler(func(name string, err error) {
		reported <- struct {
			name string
			err  error
		}{name: name, err: err}
	})
	s.AddTask("failing-task", time.Hour, func() error { return wantErr })
	if err := s.RunNow("failing-task"); !errors.Is(err, wantErr) {
		t.Fatalf("RunNow() error = %v, want %v", err, wantErr)
	}
	select {
	case result := <-reported:
		if result.name != "failing-task" || !errors.Is(result.err, wantErr) {
			t.Fatalf("reported failure = %#v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("task failure handler was not called")
	}
}

func TestPanicStillFinalizesTheRun(t *testing.T) {
	s := New()
	finished := make(chan error, 1)
	s.SetRunStartHandler(func(string, time.Time) error { return nil })
	s.SetRunFinishHandler(func(_ string, _, _ time.Time, err error) { finished <- err })
	s.AddTask("panic", time.Hour, func() error { panic("task failure") })
	s.mu.Lock()
	s.tasks["panic"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.runDueTasks()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("panic was finalized as a successful run")
		}
	case <-time.After(time.Second):
		t.Fatal("panic run was not finalized")
	}
}

func TestPanickingTaskDoesNotBlockOtherTasksOrItsNextOccurrence(t *testing.T) {
	s := New()
	started := time.Now().Add(-time.Second)
	panicRuns := make(chan int, 3)
	otherRuns := make(chan struct{}, 1)
	failed := make(chan struct{}, 3)
	s.SetErrorHandler(func(name string, err error) {
		if name == "panic" && err != nil {
			failed <- struct{}{}
		}
	})
	panicCount := 0
	s.AddTaskSchedule("panic", 20*time.Millisecond, started, nil, func() error {
		panicCount++
		panicRuns <- panicCount
		panic("task failure")
	})
	s.AddTaskSchedule("other", time.Hour, started, nil, func() error {
		otherRuns <- struct{}{}
		return nil
	})
	s.SetRunStartHandler(func(string, time.Time) error { return nil })
	s.SetRunFinishHandler(func(string, time.Time, time.Time, error) {})
	s.Start()
	defer s.Stop()

	for _, want := range []int{1, 2} {
		select {
		case got := <-panicRuns:
			if got != want {
				t.Fatalf("panic task run = %d, want %d", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("panicking task did not reach occurrence %d", want)
		}
	}
	select {
	case <-otherRuns:
	case <-time.After(time.Second):
		t.Fatal("a panic prevented another due task from running")
	}
	for range 2 {
		select {
		case <-failed:
		case <-time.After(time.Second):
			t.Fatal("panic failures reported fewer than twice")
		}
	}
}

func TestNextRunCronAndEveryExpressions(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, time.January, 2, 12, 0, 0, 0, location)
	cases := []struct {
		expression string
		want       time.Time
	}{
		{"0 3 * * *", time.Date(2026, time.January, 3, 3, 0, 0, 0, location)},
		{"0 3 * * 0", time.Date(2026, time.January, 4, 3, 0, 0, 0, location)},
		{"0 3 * jan MON", time.Date(2026, time.January, 5, 3, 0, 0, 0, location)},
		{"0 3 1 JAN-MAR *", time.Date(2026, time.February, 1, 3, 0, 0, 0, location)},
		{"0 3 * JAN,MAR SUN,TUE", time.Date(2026, time.January, 4, 3, 0, 0, 0, location)},
		{"@hourly", time.Date(2026, time.January, 2, 13, 0, 0, 0, location)},
		{"@every 15m", after.Add(15 * time.Minute)},
	}
	for _, test := range cases {
		got, err := NextRun(test.expression, after, location)
		if err != nil || !got.Equal(test.want) {
			t.Errorf("NextRun(%q) = %v, %v; want %v", test.expression, got, err, test.want)
		}
	}
	if _, err := NextRun("invalid", after, location); err == nil {
		t.Fatal("invalid schedule was accepted")
	}
}

func TestNextRunHandlesDaylightSavingGapAndOverlap(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	gapAfter := time.Date(2026, time.March, 8, 1, 59, 0, 0, location)
	gapWant := time.Date(2026, time.March, 8, 3, 0, 0, 0, location)
	gapGot, err := NextRun("30 2 * * *", gapAfter, location)
	if err != nil || !gapGot.Equal(gapWant) {
		t.Fatalf("spring-forward NextRun = %v, %v; want first valid instant %v", gapGot, err, gapWant)
	}

	firstOverlap := time.Date(2026, time.November, 1, 5, 30, 0, 0, time.UTC).In(location)
	overlapGot, err := NextRun("30 1 * * *", firstOverlap, location)
	overlapWant := time.Date(2026, time.November, 2, 1, 30, 0, 0, location)
	if err != nil || !overlapGot.Equal(overlapWant) {
		t.Fatalf("autumn-overlap NextRun = %v, %v; want next day's first occurrence %v", overlapGot, err, overlapWant)
	}
}

func TestRetryPolicyUsesExponentialDelayAndResetsAfterSuccess(t *testing.T) {
	s := New()
	runs := 0
	attempts := make(chan int, 2)
	s.AddTask("retry", time.Hour, func() error {
		runs++
		attempts <- runs
		if runs == 1 {
			return errors.New("temporary")
		}
		return nil
	})
	s.SetRetryPolicy("retry", true, 10*time.Millisecond)
	s.mu.Lock()
	s.tasks["retry"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.runDueTasks()
	select {
	case <-attempts:
	case <-time.After(time.Second):
		t.Fatal("initial task run did not start")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		task := s.GetTasks()[0]
		if runs == 1 && task.NextRun.After(time.Now()) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if runs != 1 {
		t.Fatalf("initial retry task runs = %d, want 1", runs)
	}
	time.Sleep(15 * time.Millisecond)
	s.runDueTasks()
	select {
	case <-attempts:
	case <-time.After(time.Second):
		t.Fatal("retry task did not run")
	}
	if runs != 2 {
		t.Fatalf("retry task runs = %d, want 2", runs)
	}
}

func TestStartupCatchUpRunsInOriginalScheduleOrder(t *testing.T) {
	s := New()
	var mu sync.Mutex
	var order []string
	done := make(chan struct{})
	base := time.Now().Add(-time.Hour)
	for _, task := range []struct {
		name string
		due  time.Time
	}{{"later", base.Add(time.Minute)}, {"earlier", base}} {
		name := task.name
		s.AddTaskSchedule(name, time.Hour, task.due, nil, func() error {
			mu.Lock()
			order = append(order, name)
			if len(order) == 2 {
				close(done)
			}
			mu.Unlock()
			return nil
		})
	}
	s.Start()
	defer s.Stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("startup catch-up tasks did not run")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "earlier" || order[1] != "later" {
		t.Fatalf("catch-up order = %v, want [earlier later]", order)
	}
}

func TestInterruptedTaskRunsAtStartupOutsideCatchUpWindow(t *testing.T) {
	s := New()
	ran := make(chan struct{}, 1)
	s.AddTaskAt("interrupted", time.Hour, time.Now().Add(time.Hour), func() error {
		ran <- struct{}{}
		return nil
	})
	s.QueueInterruptedTask("interrupted", time.Now().Add(-24*time.Hour))
	s.Start()
	defer s.Stop()
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("interrupted task was not queued immediately at startup")
	}
}

func TestRetryCountCanBeRestored(t *testing.T) {
	s := New()
	s.AddTask("retry", time.Hour, func() error { return errors.New("temporary") })
	s.SetRetryPolicy("retry", true, time.Second)
	s.SetRetryCount("retry", 2)
	s.mu.Lock()
	s.tasks["retry"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.runDueTasks()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		task := s.GetTasks()[0]
		remaining := time.Until(task.NextRun)
		if remaining > 0 {
			want := time.Second * 4
			if remaining > want-time.Second/2 && remaining <= want {
				return
			}
			t.Fatalf("restored retry delay = %s, want approximately %s", remaining, want)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("restored retry was not scheduled")
}

func TestRunStartPersistenceFailurePreventsTaskExecution(t *testing.T) {
	s := New()
	wantErr := errors.New("database unavailable")
	called := false
	s.SetRunStartHandler(func(string, time.Time) error { return wantErr })
	s.AddTask("persisted", time.Hour, func() error {
		called = true
		return nil
	})
	if err := s.RunNow("persisted"); !errors.Is(err, wantErr) {
		t.Fatalf("RunNow() error = %v, want %v", err, wantErr)
	}
	if called {
		t.Fatal("task executed after its running state failed to persist")
	}
	if len(s.inFlight) != 0 || len(s.active) != 0 {
		t.Fatalf("task remained active after start persistence failed: inFlight=%v active=%v", s.inFlight, s.active)
	}
}

func TestStopWaitsForRunningTasks(t *testing.T) {
	s := New()
	s.stopWait = time.Second
	started := make(chan struct{})
	release := make(chan struct{})
	s.AddTask("blocking", time.Hour, func() error {
		close(started)
		<-release
		return nil
	})
	s.mu.Lock()
	s.tasks["blocking"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.Start()
	defer s.Stop()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scheduled task did not start")
	}
	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop returned before the running task completed")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return after the task completed")
	}
}

func TestStopTimeoutFinalizesActiveTasksAndRejectsNewRuns(t *testing.T) {
	s := New()
	s.stopWait = 20 * time.Millisecond
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	s.AddTask("blocking", time.Hour, func() error {
		close(started)
		<-release
		return nil
	})
	s.mu.Lock()
	s.tasks["blocking"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()
	finalized := make(chan []string, 1)
	s.SetShutdownTimeoutHandler(func(names []string) error {
		finalized <- names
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
	case names := <-finalized:
		if len(names) != 1 || names[0] != "blocking" {
			t.Fatalf("timed-out task names = %v, want [blocking]", names)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown timeout handler was not called")
	}
	if err := s.RunNow("blocking"); err == nil {
		t.Fatal("RunNow accepted new work after shutdown started")
	}
}
