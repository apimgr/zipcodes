//go:build windows

package signal

import (
	"os"
	"os/signal"
	"syscall"
)

// Notify registers the process signals supported on Windows.
func Notify(channel chan<- os.Signal) func() {
	signal.Notify(channel, os.Interrupt, syscall.SIGTERM)
	return func() { signal.Stop(channel) }
}

// ActionFor maps a received Windows signal to its process-level action.
func ActionFor(os.Signal) Action {
	return ActionShutdown
}
