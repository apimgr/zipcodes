package app

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestRunProcessHandlesSignalQueuedBeforeWait(t *testing.T) {
	signals := make(chan os.Signal, 1)
	queued := os.Interrupt
	signals <- queued
	shutdown := make(chan struct{}, 1)
	_, err := RunProcess(context.Background(), ProcessConfig{
		signals: signals,
		Shutdown: func(context.Context, bool) error {
			shutdown <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunProcess returned %v", err)
	}
	select {
	case <-shutdown:
	default:
		t.Fatal("RunProcess did not handle the signal queued before it began waiting")
	}
}

func TestRunProcessHandlesReloadThenRestart(t *testing.T) {
	reload := make(chan struct{}, 1)
	restart := make(chan struct{}, 1)
	reloaded := make(chan struct{}, 1)
	shutdown := make(chan bool, 1)
	result := make(chan error, 1)
	go func() {
		_, err := RunProcess(context.Background(), ProcessConfig{
			Reload:   reload,
			Restart:  restart,
			OnReload: func() { reloaded <- struct{}{} },
			Shutdown: func(_ context.Context, forRestart bool) error {
				shutdown <- forRestart
				return nil
			},
		})
		result <- err
	}()
	reload <- struct{}{}
	select {
	case <-reloaded:
	case <-time.After(5 * time.Second):
		t.Fatal("reload callback did not run")
	}
	restart <- struct{}{}
	select {
	case forRestart := <-shutdown:
		if !forRestart {
			t.Fatal("shutdown did not report the restart request")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown callback did not run")
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("RunProcess returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunProcess did not return after restart")
	}
}

func TestRunProcessValidatesConfiguration(t *testing.T) {
	var missingContext context.Context
	if _, err := RunProcess(missingContext, ProcessConfig{}); err == nil {
		t.Fatal("RunProcess accepted a nil context")
	}
	if _, err := RunProcess(context.Background(), ProcessConfig{}); err == nil {
		t.Fatal("RunProcess accepted a missing shutdown callback")
	}
}
