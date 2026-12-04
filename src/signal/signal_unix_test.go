//go:build !windows

package signal

import (
	"syscall"
	"testing"
)

func TestUnixActionForShutdownSignals(t *testing.T) {
	for _, received := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.Signal(37)} {
		if got := ActionFor(received); got != ActionShutdown {
			t.Errorf("ActionFor(%d) = %d, want shutdown", received, got)
		}
	}
}
