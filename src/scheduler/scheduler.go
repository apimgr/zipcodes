package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/server/metrics"
)

// Task represents a scheduled task
type Task struct {
	Name             string
	Interval         time.Duration
	Func             func() error
	ContextFunc      func(context.Context) error
	Timeout          time.Duration
	LastRun          time.Time
	NextRun          time.Time
	overlapNextRun   time.Time
	catchUpOrder     time.Time
	Enabled          bool
	NextRunFunc      func(time.Time) time.Time
	RetryOnFail      bool
	RetryDelay       time.Duration
	OnNextRun        func(time.Time)
	OnNextRunContext func(context.Context, time.Time)
	retryCount       int
}

// Scheduler manages periodic tasks
type Scheduler struct {
	tasks            map[string]*Task
	stop             chan struct{}
	running          bool
	stopping         bool
	inFlight         map[string]bool
	active           map[string]bool
	activeCancels    map[string]context.CancelFunc
	shutdownTimedOut map[string]bool
	workers          sync.WaitGroup
	stopped          chan struct{}
	stopWait         time.Duration
	onError          func(string, error)
	onErrorContext   func(context.Context, string, error)
	onStart          func(string, time.Time) error
	onStartContext   func(context.Context, string, time.Time) error
	onSkippedContext func(context.Context, string, time.Time) error
	onFinish         func(string, time.Time, time.Time, error)
	onStopTimeout    func([]string) error
	heartbeat        time.Time
	mu               sync.RWMutex
}

type manualRunContextKey struct{}

type taskDeadlineError struct {
	timeout time.Duration
}

func (err taskDeadlineError) Error() string {
	return fmt.Sprintf("task exceeded its %s deadline", err.timeout)
}

func (err taskDeadlineError) Unwrap() error {
	return context.DeadlineExceeded
}

// IsManualRun reports whether a task context came from an explicit RunNow call.
func IsManualRun(ctx context.Context) bool {
	manual, _ := ctx.Value(manualRunContextKey{}).(bool)
	return manual
}

// New creates a new scheduler
func New() *Scheduler {
	return &Scheduler{
		tasks:            make(map[string]*Task),
		stop:             make(chan struct{}),
		inFlight:         make(map[string]bool),
		active:           make(map[string]bool),
		activeCancels:    make(map[string]context.CancelFunc),
		shutdownTimedOut: make(map[string]bool),
		stopped:          make(chan struct{}),
		stopWait:         30 * time.Second,
	}
}

// SetErrorHandler registers a callback for scheduled task failures.
func (s *Scheduler) SetErrorHandler(handler func(string, error)) {
	s.mu.Lock()
	s.onError = handler
	s.onErrorContext = nil
	s.mu.Unlock()
}

// SetErrorHandlerContext registers a failure callback that shares the task's remaining deadline.
func (s *Scheduler) SetErrorHandlerContext(handler func(context.Context, string, error)) {
	s.mu.Lock()
	s.onErrorContext = handler
	s.onError = nil
	s.mu.Unlock()
}

// SetRunStartHandler registers a callback that persists the start of every run.
func (s *Scheduler) SetRunStartHandler(handler func(string, time.Time) error) {
	s.mu.Lock()
	s.onStart = handler
	s.onStartContext = nil
	s.mu.Unlock()
}

// SetRunStartHandlerContext registers a start callback bounded by the task deadline.
func (s *Scheduler) SetRunStartHandlerContext(handler func(context.Context, string, time.Time) error) {
	s.mu.Lock()
	s.onStartContext = handler
	s.onStart = nil
	s.mu.Unlock()
}

// SetSkippedRunHandlerContext registers persistence for scheduled occurrences
// skipped because the task was still running.
func (s *Scheduler) SetSkippedRunHandlerContext(handler func(context.Context, string, time.Time) error) {
	s.mu.Lock()
	s.onSkippedContext = handler
	s.mu.Unlock()
}

// SetShutdownTimeoutHandler finalizes task state when executions exceed the shutdown grace period.
func (s *Scheduler) SetShutdownTimeoutHandler(handler func([]string) error) {
	s.mu.Lock()
	s.onStopTimeout = handler
	s.mu.Unlock()
}

// SetRunFinishHandler registers a callback that finalizes runs left open by task panics or persistence errors.
func (s *Scheduler) SetRunFinishHandler(handler func(string, time.Time, time.Time, error)) {
	s.mu.Lock()
	s.onFinish = handler
	s.mu.Unlock()
}

// SetRetryPolicy configures the built-in bounded exponential retry policy.
func (s *Scheduler) SetRetryPolicy(name string, enabled bool, delay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		task.RetryOnFail = enabled
		task.RetryDelay = delay
		task.retryCount = 0
	}
}

// SetRetryCount restores the persisted consecutive-failure count for a task.
func (s *Scheduler) SetRetryCount(name string, count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		if count < 0 {
			count = 0
		}
		if count > 3 {
			count = 3
		}
		task.retryCount = count
	}
}

// SetNextRunHandler persists each computed cadence, including retry backoff.
func (s *Scheduler) SetNextRunHandler(name string, handler func(time.Time)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		task.OnNextRun = handler
		task.OnNextRunContext = nil
	}
}

// SetNextRunHandlerContext persists each computed cadence under the run context.
func (s *Scheduler) SetNextRunHandlerContext(name string, handler func(context.Context, time.Time)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		task.OnNextRun = nil
		task.OnNextRunContext = handler
	}
}

// QueueInterruptedTask schedules interrupted work at startup while preserving its original order.
func (s *Scheduler) QueueInterruptedTask(name string, scheduled time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok && !scheduled.IsZero() {
		task.catchUpOrder = scheduled
		task.NextRun = time.Now()
	}
}

// AddTask adds a new task to the scheduler
func (s *Scheduler) AddTask(name string, interval time.Duration, fn func() error) {
	s.AddTaskAt(name, interval, time.Now().Add(interval), fn)
}

// AddTaskAt registers a task with a persisted or otherwise selected first run.
func (s *Scheduler) AddTaskAt(name string, interval time.Duration, nextRun time.Time, fn func() error) {
	s.AddTaskSchedule(name, interval, nextRun, nil, fn)
}

// AddTaskSchedule registers a task with a persisted first run and custom cadence.
func (s *Scheduler) AddTaskSchedule(name string, interval time.Duration, nextRun time.Time, nextRunFunc func(time.Time) time.Time, fn func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[name] = &Task{Name: name, Interval: interval, Func: fn, NextRun: nextRun, catchUpOrder: nextRun, Enabled: true, NextRunFunc: nextRunFunc}
	log.Printf("DEBUG Scheduler: Added task '%s' (interval: %v)", name, interval)
}

func (s *Scheduler) AddTaskScheduleContext(name string, interval time.Duration, nextRun time.Time, nextRunFunc func(time.Time) time.Time, timeout time.Duration, fn func(context.Context) error) {
	if timeout <= 0 {
		timeout = time.Hour
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[name] = &Task{Name: name, Interval: interval, ContextFunc: fn, Timeout: timeout, NextRun: nextRun, catchUpOrder: nextRun, Enabled: true, NextRunFunc: nextRunFunc}
	log.Printf("DEBUG Scheduler: Added task '%s' (interval: %v)", name, interval)
}

// RemoveTask removes a task from the scheduler
func (s *Scheduler) RemoveTask(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tasks, name)
	log.Printf("DEBUG Scheduler: Removed task '%s'", name)
}

// EnableTask enables a task
func (s *Scheduler) EnableTask(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		task.Enabled = true
		task.NextRun = time.Now().Add(task.Interval)
	}
}

// DisableTask disables a task
func (s *Scheduler) DisableTask(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task, ok := s.tasks[name]; ok {
		task.Enabled = false
	}
}

// Start begins the scheduler loop
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.running || s.stopping {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.heartbeat = time.Now()
	s.stop = make(chan struct{})
	s.stopped = make(chan struct{})
	s.workers.Add(1)
	taskNames := make([]string, 0, len(s.tasks))
	for name := range s.tasks {
		taskNames = append(taskNames, name)
	}
	catchUp := make([]*Task, 0)
	now := time.Now()
	for _, task := range s.tasks {
		if task.Enabled && !s.inFlight[task.Name] && !task.NextRun.After(now) {
			s.inFlight[task.Name] = true
			task.overlapNextRun = nextScheduledOccurrence(task, task.NextRun)
			catchUp = append(catchUp, task)
		}
	}
	if len(catchUp) > 0 {
		s.workers.Add(1)
	}
	s.mu.Unlock()
	sort.Strings(taskNames)
	log.Printf("INFO Scheduler: Started with tasks: %s", strings.Join(taskNames, ", "))
	sort.Slice(catchUp, func(i, j int) bool {
		if catchUp[i].catchUpOrder.Equal(catchUp[j].catchUpOrder) {
			return catchUp[i].Name < catchUp[j].Name
		}
		return catchUp[i].catchUpOrder.Before(catchUp[j].catchUpOrder)
	})
	if len(catchUp) > 0 {
		go func() {
			defer s.workers.Done()
			for _, task := range catchUp {
				select {
				case <-s.stop:
					s.mu.Lock()
					delete(s.inFlight, task.Name)
					s.mu.Unlock()
					continue
				default:
					_ = s.executeTask(task)
				}
			}
		}()
	}

	go func() {
		defer s.workers.Done()
		// Poll periodically for tasks that have become due.
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-s.stop:
				log.Println("Scheduler: Stopped")
				return
			case <-ticker.C:
				s.mu.Lock()
				s.heartbeat = time.Now()
				s.mu.Unlock()
				s.runDueTasks()
			}
		}
	}()
}

// HealthOK reports whether the scheduler loop heartbeat is within twice the
// shortest enabled task interval.
func (s *Scheduler) HealthOK(now time.Time) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.running || s.heartbeat.IsZero() {
		return false
	}
	shortest := time.Duration(0)
	for _, task := range s.tasks {
		if task.Enabled && task.Interval > 0 && (shortest == 0 || task.Interval < shortest) {
			shortest = task.Interval
		}
	}
	if shortest == 0 {
		shortest = time.Minute
	}
	return now.Sub(s.heartbeat) <= 2*shortest
}

// Stop stops the scheduler
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if s.stopping {
		stopped := s.stopped
		s.mu.Unlock()
		<-stopped
		return
	}
	if !s.running && len(s.inFlight) == 0 {
		s.mu.Unlock()
		return
	}
	s.stopping = true
	close(s.stop)
	s.running = false
	stopped := s.stopped
	stopWait := s.stopWait
	if stopWait <= 0 {
		stopWait = 30 * time.Second
	}
	s.mu.Unlock()

	waited := make(chan struct{})
	go func() {
		s.workers.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		log.Println("Scheduler: Stopped")
	case <-time.After(stopWait):
		s.mu.Lock()
		names := make([]string, 0, len(s.active))
		cancels := make([]context.CancelFunc, 0, len(s.activeCancels))
		for name := range s.active {
			names = append(names, name)
			s.shutdownTimedOut[name] = true
		}
		for _, cancel := range s.activeCancels {
			cancels = append(cancels, cancel)
		}
		handler := s.onStopTimeout
		s.mu.Unlock()
		for _, cancel := range cancels {
			cancel()
		}
		sort.Strings(names)
		if len(names) > 0 && handler != nil {
			if err := invokeShutdownTimeoutHandler(handler, names); err != nil {
				log.Printf("ERROR Scheduler: Could not finalize timed-out runs: %v", err)
			}
		}
		log.Printf("ERROR Scheduler: Shutdown grace period expired with running tasks: %s", strings.Join(names, ", "))
	}
	close(stopped)
}

// runDueTasks executes due tasks independently and avoids overlapping runs.
func (s *Scheduler) runDueTasks() {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	now := time.Now()
	dueTasks := make([]*Task, 0)
	skipped := make([]skippedOccurrence, 0)
	for name, task := range s.tasks {
		if !task.Enabled {
			continue
		}
		if s.inFlight[name] {
			if task.overlapNextRun.IsZero() {
				task.overlapNextRun = task.NextRun
			}
			for !task.overlapNextRun.After(now) {
				skipped = append(skipped, skippedOccurrence{name: name, at: task.overlapNextRun})
				task.overlapNextRun = nextScheduledOccurrence(task, task.overlapNextRun)
			}
			continue
		}
		if now.Before(task.NextRun) {
			continue
		}
		s.inFlight[name] = true
		task.overlapNextRun = nextScheduledOccurrence(task, task.NextRun)
		dueTasks = append(dueTasks, task)
	}
	s.workers.Add(len(dueTasks))
	skippedHandler := s.onSkippedContext
	s.mu.Unlock()
	s.recordSkippedOccurrences(skippedHandler, skipped)

	for _, task := range dueTasks {
		go func(task *Task) {
			defer s.workers.Done()
			_ = s.executeTask(task)
		}(task)
	}
}

// executeTask isolates task failures and always advances the next run time.
func (s *Scheduler) executeTask(task *Task) (resultErr error) {
	return s.executeTaskMode(task, false)
}

func (s *Scheduler) executeTaskMode(task *Task, manual bool) (resultErr error) {
	s.mu.Lock()
	if s.stopping {
		delete(s.inFlight, task.Name)
		task.overlapNextRun = time.Time{}
		s.mu.Unlock()
		return fmt.Errorf("scheduler is stopping")
	}
	s.active[task.Name] = true
	timeout := task.Timeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	if manual {
		ctx = context.WithValue(ctx, manualRunContextKey{}, true)
		if task.overlapNextRun.IsZero() {
			task.overlapNextRun = task.NextRun
			if !task.NextRun.After(time.Now()) {
				task.overlapNextRun = nextScheduledOccurrence(task, task.NextRun)
			}
		}
	}
	s.activeCancels[task.Name] = cancel
	startHandler := s.onStart
	startContextHandler := s.onStartContext
	s.mu.Unlock()
	log.Printf("DEBUG Scheduler: Running task '%s'", task.Name)
	started := time.Now()
	if startHandler != nil || startContextHandler != nil {
		startErr := invokeTaskStartHandler(task.Name, func() error {
			if startContextHandler != nil {
				return startContextHandler(ctx, task.Name, started)
			}
			return startHandler(task.Name, started)
		})
		if startErr != nil {
			cancel()
			s.mu.Lock()
			delete(s.active, task.Name)
			delete(s.activeCancels, task.Name)
			delete(s.inFlight, task.Name)
			task.overlapNextRun = time.Time{}
			task.NextRun = time.Now().Add(time.Minute)
			s.mu.Unlock()
			log.Printf("ERROR Scheduler: Could not persist running state for task '%s': %v", task.Name, startErr)
			return fmt.Errorf("persist running state: %w", startErr)
		}
	}
	metrics.RecordSchedulerTaskStart(task.Name)
	var taskErr error
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("WARN Scheduler: Task '%s' panicked: %v", task.Name, recovered)
			taskErr = fmt.Errorf("scheduled task panicked")
		}
		metrics.RecordSchedulerTaskEnd(task.Name, time.Since(started), taskErr)
		var skipped []skippedOccurrence
		s.mu.Lock()
		shutdownTimedOut := s.shutdownTimedOut[task.Name]
		task.LastRun = time.Now()
		finished := task.LastRun
		retriesExhausted := !shutdownTimedOut && taskErr != nil && task.RetryOnFail && task.retryCount >= 3
		notifyFailure := !shutdownTimedOut && taskErr != nil && (!task.RetryOnFail || retriesExhausted)
		if !shutdownTimedOut {
			skipped = append(skipped, s.collectSkippedOccurrencesLocked(task, finished)...)
			task.NextRun = task.nextAfter(task.LastRun, taskErr)
		}
		nextRun := task.NextRun
		nextRunHandler := task.OnNextRun
		nextRunContextHandler := task.OnNextRunContext
		if retriesExhausted {
			log.Printf("ERROR Scheduler: Task '%s' exhausted retries", task.Name)
		}
		delete(s.inFlight, task.Name)
		delete(s.active, task.Name)
		delete(s.activeCancels, task.Name)
		delete(s.shutdownTimedOut, task.Name)
		handler := s.onError
		contextHandler := s.onErrorContext
		finishHandler := s.onFinish
		skippedHandler := s.onSkippedContext
		s.mu.Unlock()
		s.recordSkippedOccurrences(skippedHandler, skipped)
		if finishHandler != nil && !shutdownTimedOut {
			invokeTaskCallback(task.Name, "finish", func() {
				finishHandler(task.Name, started, finished, taskErr)
			})
		}
		if nextRunContextHandler != nil && !shutdownTimedOut {
			invokeTaskCallback(task.Name, "next-run", func() {
				nextRunContextHandler(ctx, nextRun)
			})
		} else if nextRunHandler != nil && !shutdownTimedOut {
			invokeTaskCallback(task.Name, "next-run", func() {
				nextRunHandler(nextRun)
			})
		}
		if notifyFailure {
			if contextHandler != nil {
				invokeTaskCallback(task.Name, "failure", func() {
					contextHandler(ctx, task.Name, taskErr)
				})
			} else if handler != nil {
				invokeTaskCallback(task.Name, "failure", func() {
					handler(task.Name, taskErr)
				})
			}
		}
		cancel()
		resultErr = taskErr
	}()
	taskErr = runTaskFunc(task, ctx)
	if taskErr != nil {
		s.mu.RLock()
		shutdownTimedOut := s.shutdownTimedOut[task.Name]
		s.mu.RUnlock()
		if !shutdownTimedOut {
			log.Printf("WARN Scheduler: Task '%s' failed: %v", task.Name, taskErr)
		}
		return taskErr
	}
	log.Printf("DEBUG Scheduler: Task '%s' completed", task.Name)
	return nil
}

type skippedOccurrence struct {
	name string
	at   time.Time
}

func nextScheduledOccurrence(task *Task, after time.Time) time.Time {
	if task.NextRunFunc != nil {
		if next := task.NextRunFunc(after); next.After(after) {
			return next
		}
	}
	if task.Interval > 0 {
		return after.Add(task.Interval)
	}
	return after.Add(time.Minute)
}

func (s *Scheduler) collectSkippedOccurrencesLocked(task *Task, finished time.Time) []skippedOccurrence {
	var skipped []skippedOccurrence
	for !task.overlapNextRun.IsZero() && !task.overlapNextRun.After(finished) {
		skipped = append(skipped, skippedOccurrence{name: task.Name, at: task.overlapNextRun})
		task.overlapNextRun = nextScheduledOccurrence(task, task.overlapNextRun)
	}
	return skipped
}

func (s *Scheduler) recordSkippedOccurrences(handler func(context.Context, string, time.Time) error, skipped []skippedOccurrence) {
	for _, occurrence := range skipped {
		log.Printf("DEBUG Scheduler: Task '%s' occurrence at %s skipped because the previous run was still active", occurrence.name, occurrence.at.UTC().Format(time.RFC3339))
		if handler == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := invokeSkippedRunHandler(ctx, handler, occurrence.name, occurrence.at)
		cancel()
		if err != nil {
			log.Printf("WARN Scheduler: Could not persist skipped occurrence for task '%s': %v", occurrence.name, err)
		}
	}
}

func invokeSkippedRunHandler(ctx context.Context, handler func(context.Context, string, time.Time) error, name string, at time.Time) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("task '%s' skipped-run callback panicked", name)
		}
	}()
	return handler(ctx, name, at)
}

func invokeTaskStartHandler(name string, handler func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("task '%s' run-start callback panicked", name)
		}
	}()
	return handler()
}

func invokeTaskCallback(name, phase string, callback func()) {
	defer func() {
		if recover() != nil {
			log.Printf("ERROR Scheduler: Task '%s' %s callback panicked", name, phase)
		}
	}()
	callback()
}

func invokeShutdownTimeoutHandler(handler func([]string) error, names []string) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("scheduler shutdown-timeout callback panicked")
		}
	}()
	return handler(names)
}

func runTaskFunc(task *Task, ctx context.Context) error {
	if task.ContextFunc == nil {
		return task.Func()
	}
	err := task.ContextFunc(ctx)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return taskDeadlineError{timeout: task.Timeout}
	}
	if ctx.Err() != nil {
		if err == nil {
			return ctx.Err()
		}
		if !errors.Is(err, ctx.Err()) {
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}

// RunNow immediately runs a task by name
func (s *Scheduler) RunNow(name string) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return fmt.Errorf("scheduler is stopping")
	}
	task, ok := s.tasks[name]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("scheduled task %q does not exist", name)
	}
	if s.inFlight[name] {
		s.mu.Unlock()
		return fmt.Errorf("scheduled task %q is already running", name)
	}
	if !task.Enabled {
		s.mu.Unlock()
		return fmt.Errorf("scheduled task %q is disabled", name)
	}
	s.inFlight[name] = true
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	return s.executeTaskMode(task, true)
}

func (task *Task) nextAfter(after time.Time, taskErr error) time.Time {
	if taskErr != nil && task.RetryOnFail && task.retryCount < 3 {
		delay := task.RetryDelay
		if delay <= 0 {
			delay = 5 * time.Minute
		}
		delay *= time.Duration(1 << task.retryCount)
		task.retryCount++
		return after.Add(delay)
	}
	task.retryCount = 0
	if task.NextRunFunc != nil {
		return task.NextRunFunc(after)
	}
	return after.Add(task.Interval)
}

// GetTasks returns all registered tasks
func (s *Scheduler) GetTasks() []Task {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tasks := make([]Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		tasks = append(tasks, *t)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].Name < tasks[j].Name })
	return tasks
}

// ParseInterval parses interval strings like "hourly", "daily", "weekly"
func ParseInterval(s string) time.Duration {
	s = strings.TrimPrefix(s, "@every ")
	switch s {
	case "minutely":
		return time.Minute
	case "hourly":
		return time.Hour
	case "daily":
		return 24 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	case "monthly":
		return 30 * 24 * time.Hour
	default:
		// Try to parse as duration
		if d, err := time.ParseDuration(s); err == nil {
			return d
		}
		return 24 * time.Hour // Default to daily
	}
}

// NextRun returns the next instant matching a five-field cron expression or
// one of the supported descriptors. The expression is evaluated in location.
func NextRun(expression string, after time.Time, location *time.Location) (time.Time, error) {
	if location == nil {
		location = time.UTC
	}
	expression = strings.TrimSpace(expression)
	if strings.HasPrefix(expression, "@every ") {
		interval, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(expression, "@every ")))
		if err != nil || interval < 10*time.Second {
			return time.Time{}, fmt.Errorf("invalid @every schedule %q", expression)
		}
		return after.Add(interval), nil
	}
	descriptors := map[string]string{"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *"}
	if expanded, ok := descriptors[expression]; ok {
		expression = expanded
	}
	fields := strings.Fields(expression)
	if len(fields) != 5 {
		return time.Time{}, fmt.Errorf("invalid cron schedule %q: expected five fields", expression)
	}
	limits := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	fieldNames := []map[string]int{
		nil,
		nil,
		nil,
		{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12},
		{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6},
	}
	sets := make([]map[int]bool, len(fields))
	for index, field := range fields {
		set, err := parseCronField(field, limits[index][0], limits[index][1], fieldNames[index])
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid cron schedule %q: %w", expression, err)
		}
		sets[index] = set
	}
	next := after.In(location).Truncate(time.Minute).Add(time.Minute)
	previous := next.Add(-time.Minute)
	for attempts := 0; attempts < 5*366*24*60; attempts++ {
		local := next.In(location)
		previousLocal := previous.In(location)
		if cronGapContainsMatch(previousLocal, local, sets, fields) {
			return next, nil
		}
		if sets[0][local.Minute()] && sets[1][local.Hour()] && cronDateMatches(local, sets, fields) && sets[3][int(local.Month())] && !cronSecondOccurrence(next, location) {
			return next, nil
		}
		previous = next
		next = next.Add(time.Minute)
	}
	return time.Time{}, fmt.Errorf("cron schedule %q has no run in five years", expression)
}

func cronDateMatches(local time.Time, sets []map[int]bool, fields []string) bool {
	weekday := int(local.Weekday())
	dayOfMonthMatches := sets[2][local.Day()]
	dayOfWeekMatches := sets[4][weekday] || (weekday == 0 && sets[4][7])
	domWildcard := strings.HasPrefix(fields[2], "*")
	dowWildcard := strings.HasPrefix(fields[4], "*")
	if domWildcard && dowWildcard {
		return true
	}
	if domWildcard {
		return dayOfWeekMatches
	}
	if dowWildcard {
		return dayOfMonthMatches
	}
	return dayOfMonthMatches || dayOfWeekMatches
}

func cronGapContainsMatch(previous, current time.Time, sets []map[int]bool, fields []string) bool {
	previousWall := time.Date(previous.Year(), previous.Month(), previous.Day(), previous.Hour(), previous.Minute(), 0, 0, time.UTC)
	currentWall := time.Date(current.Year(), current.Month(), current.Day(), current.Hour(), current.Minute(), 0, 0, time.UTC)
	if currentWall.Sub(previousWall) <= time.Minute {
		return false
	}
	for candidate := previousWall.Add(time.Minute); candidate.Before(currentWall); candidate = candidate.Add(time.Minute) {
		if sets[0][candidate.Minute()] && sets[1][candidate.Hour()] && cronDateMatches(candidate, sets, fields) && sets[3][int(candidate.Month())] {
			return true
		}
	}
	return false
}

func cronSecondOccurrence(candidate time.Time, location *time.Location) bool {
	local := candidate.In(location)
	wall := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), time.UTC)
	for sample := candidate.Add(-26 * time.Hour); !sample.After(candidate.Add(26 * time.Hour)); sample = sample.Add(15 * time.Minute) {
		_, offset := sample.In(location).Zone()
		first := wall.Add(-time.Duration(offset) * time.Second)
		if first.Before(candidate) && first.In(location).Format("2006-01-02 15:04:05.999999999") == local.Format("2006-01-02 15:04:05.999999999") {
			return true
		}
	}
	return false
}

func parseCronField(field string, minimum, maximum int, names map[string]int) (map[int]bool, error) {
	values := make(map[int]bool)
	for _, item := range strings.Split(field, ",") {
		step := 1
		base := item
		if parts := strings.Split(item, "/"); len(parts) == 2 {
			base = parts[0]
			parsed, err := strconv.Atoi(parts[1])
			if err != nil || parsed < 1 {
				return nil, fmt.Errorf("invalid step %q", item)
			}
			step = parsed
		} else if len(parts) > 2 {
			return nil, fmt.Errorf("invalid field item %q", item)
		}
		start, end := minimum, maximum
		if base != "*" {
			bounds := strings.Split(base, "-")
			if len(bounds) > 2 {
				return nil, fmt.Errorf("invalid range %q", item)
			}
			var err error
			start, err = parseCronValue(bounds[0], names)
			if err != nil {
				return nil, fmt.Errorf("invalid value %q", bounds[0])
			}
			end = start
			if len(bounds) == 2 {
				end, err = parseCronValue(bounds[1], names)
				if err != nil {
					return nil, fmt.Errorf("invalid value %q", bounds[1])
				}
			}
		}
		if start < minimum || end > maximum || start > end {
			return nil, fmt.Errorf("value out of range in %q", item)
		}
		for value := start; value <= end; value += step {
			values[value] = true
		}
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("empty field")
	}
	return values, nil
}

func parseCronValue(value string, names map[string]int) (int, error) {
	if number, err := strconv.Atoi(value); err == nil {
		return number, nil
	}
	if number, ok := names[strings.ToLower(value)]; ok {
		return number, nil
	}
	return 0, fmt.Errorf("invalid value %q", value)
}
