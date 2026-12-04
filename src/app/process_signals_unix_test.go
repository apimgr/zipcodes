//go:build !windows

package app

import (
	"context"
	processsignal "github.com/apimgr/zipcodes/src/signal"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestRunProcessDispatchesUnixSignals(t *testing.T) {
	signals := make(chan os.Signal, 1)
	reopened := make(chan struct{}, 1)
	status := make(chan struct{}, 1)
	shutdown := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		_, err := RunProcess(context.Background(), ProcessConfig{
			signals:      signals,
			OnReopenLogs: func() { reopened <- struct{}{} },
			OnStatus:     func() { status <- struct{}{} },
			Shutdown: func(context.Context, bool) error {
				shutdown <- struct{}{}
				return nil
			},
		})
		result <- err
	}()
	for _, action := range []struct {
		signal os.Signal
		wait   <-chan struct{}
	}{
		{signal: syscall.SIGUSR1, wait: reopened},
		{signal: syscall.SIGUSR2, wait: status},
	} {
		signals <- action.signal
		select {
		case <-action.wait:
		case <-time.After(5 * time.Second):
			t.Fatalf("signal %s callback did not run", action.signal)
		}
	}
	signals <- syscall.SIGQUIT
	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("SIGQUIT did not start graceful shutdown")
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("RunProcess returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunProcess did not return after SIGQUIT")
	}
}

func TestUnixProcessSignalActions(t *testing.T) {
	for _, test := range []struct {
		signal os.Signal
		want   processsignal.Action
	}{
		{signal: syscall.SIGHUP, want: processsignal.ActionIgnore},
		{signal: syscall.SIGUSR1, want: processsignal.ActionReopenLogs},
		{signal: syscall.SIGUSR2, want: processsignal.ActionStatus},
		{signal: syscall.SIGTERM, want: processsignal.ActionShutdown},
	} {
		if got := processsignal.ActionFor(test.signal); got != test.want {
			t.Errorf("ActionFor(%s) = %d; want %d", test.signal, got, test.want)
		}
	}
}
