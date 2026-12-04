//go:build !windows

package signal

import (
	"os"
	"os/signal"
	"runtime"
	"syscall"
)

// Notify registers the process signals supported on Unix platforms.
func Notify(channel chan<- os.Signal) func() {
	signals := []os.Signal{
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGQUIT,
		syscall.SIGHUP,
		syscall.SIGUSR1,
		syscall.SIGUSR2,
	}
	if runtime.GOOS == "linux" {
		signals = append(signals, syscall.Signal(37))
	}
	signal.Notify(channel, signals...)
	return func() { signal.Stop(channel) }
}

// ActionFor maps a received Unix signal to its process-level action.
func ActionFor(received os.Signal) Action {
	switch received {
	case syscall.SIGHUP:
		return ActionIgnore
	case syscall.SIGUSR1:
		return ActionReopenLogs
	case syscall.SIGUSR2:
		return ActionStatus
	default:
		return ActionShutdown
	}
}
