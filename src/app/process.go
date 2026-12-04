package app

import (
	"context"
	processsignal "github.com/apimgr/zipcodes/src/signal"
	"os"
)

// ProcessConfig describes the process-level events that control a running
// application. Callbacks keep resource-specific reload and teardown in their
// owning packages while RunProcess owns signal and cancellation handling.
type ProcessConfig struct {
	Restart      <-chan struct{}
	Reload       <-chan struct{}
	OnReload     func()
	OnReopenLogs func()
	OnStatus     func()
	Shutdown     func(context.Context, bool) error
	signals      <-chan os.Signal
}

// RunProcess waits for a termination signal, cancellation, restart request,
// or reload request, then invokes the configured lifecycle callbacks.
func RunProcess(ctx context.Context, cfg ProcessConfig) (bool, error) {
	if ctx == nil {
		return false, ErrContextRequired
	}
	if cfg.Shutdown == nil {
		return false, ErrShutdownRequired
	}
	quit := cfg.signals
	if quit == nil {
		signalQueue := make(chan os.Signal, 1)
		stopSignals := processsignal.Notify(signalQueue)
		defer stopSignals()
		quit = signalQueue
	}
	var restart bool
	for {
		select {
		case <-ctx.Done():
			return restart, cfg.Shutdown(ctx, restart)
		case received := <-quit:
			switch processsignal.ActionFor(received) {
			case processsignal.ActionIgnore:
				continue
			case processsignal.ActionReopenLogs:
				if cfg.OnReopenLogs != nil {
					cfg.OnReopenLogs()
				}
			case processsignal.ActionStatus:
				if cfg.OnStatus != nil {
					cfg.OnStatus()
				}
			default:
				return restart, cfg.Shutdown(ctx, restart)
			}
		case <-cfg.Restart:
			restart = true
			return restart, cfg.Shutdown(ctx, restart)
		case <-cfg.Reload:
			if cfg.OnReload != nil {
				cfg.OnReload()
			}
		}
	}
}
