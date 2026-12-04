//go:build !windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func StartDaemon(languages ...string) (bool, error) {
	if os.Getenv("_DAEMON_CHILD") != "" || os.Getppid() == 1 {
		return false, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("resolve server executable: %w", err)
	}
	args := make([]string, 0, len(os.Args)-1)
	for _, arg := range os.Args[1:] {
		if arg != "--daemon" {
			args = append(args, arg)
		}
	}
	command := exec.Command(executable, args...)
	command.Env = append(os.Environ(), "_DAEMON_CHILD=1")
	command.Stdin, command.Stdout, command.Stderr = nil, nil, nil
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return false, fmt.Errorf("start daemon: %w", err)
	}
	language := ""
	if len(languages) > 0 {
		language = languages[0]
	}
	fmt.Println(daemonStartedMessage(language, command.Process.Pid))
	return true, nil
}
