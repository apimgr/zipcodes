//go:build !linux && !windows

package overlay

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func setParentDeathSignal(*exec.Cmd) {}

func stopI2PD(cmd *exec.Cmd, exited <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

func stopTorProcess(cmd *exec.Cmd, exited <-chan struct{}) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return err
	}
	select {
	case <-exited:
		return nil
	case <-time.After(5 * time.Second):
	}
	if err := cmd.Process.Kill(); err != nil && err != os.ErrProcessDone {
		return err
	}
	<-exited
	return nil
}

func reapStaleI2PD(string, string) error { return nil }
