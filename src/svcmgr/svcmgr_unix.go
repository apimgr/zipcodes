//go:build !windows

package svcmgr

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"

	"github.com/charmbracelet/x/term"
)

func terminalAvailable() bool { return term.IsTerminal(os.Stdin.Fd()) }

func platformIsElevated() bool { return os.Geteuid() == 0 }

func platformCanElevate() bool {
	switch runtime.GOOS {
	case "linux":
		return commandWorks("sudo", "-n", "true") || memberOfAnyGroup("sudo", "wheel", "admin") || doasPermitted() || graphicalSession() && commandAvailable("pkexec")
	case "darwin":
		return memberOfAnyGroup("admin") || graphicalSession() && commandAvailable("osascript")
	case "freebsd", "openbsd", "netbsd":
		return doasPermitted() || commandWorks("sudo", "-n", "true")
	default:
		return false
	}
}

func platformRunElevated(args []string, _ string) error {
	if len(args) == 0 {
		return fmt.Errorf("no command to relaunch")
	}
	methods := elevationMethods()
	var lastErr error
	for _, method := range methods {
		if !commandAvailable(method.name) {
			continue
		}
		if !terminalAvailable() && method.name != "pkexec" && method.name != "osascript" {
			continue
		}
		if method.name == "osascript" {
			if err := runMacOSAdministratorCommand(args); err == nil {
				return nil
			} else {
				lastErr = err
			}
			continue
		}
		commandArgs := append(append([]string(nil), method.args...), args...)
		cmd := exec.Command(method.name, commandArgs...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if (runtime.GOOS == "linux" || runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd") && terminalAvailable() {
		command := make([]string, len(args))
		for index, arg := range args {
			command[index] = shellQuote(arg)
		}
		cmd := exec.Command("su", "-c", "exec "+strings.Join(command, " "))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		return fmt.Errorf("no detected privilege method is available")
	}
	return fmt.Errorf("all detected privilege methods failed: %w", lastErr)
}

type elevationMethod struct {
	name string
	args []string
}

func elevationMethods() []elevationMethod {
	methods := []elevationMethod{}
	switch runtime.GOOS {
	case "linux":
		methods = append(methods,
			elevationMethod{name: "sudo"},
			elevationMethod{name: "doas"},
			elevationMethod{name: "pkexec"},
		)
	case "darwin":
		methods = append(methods, elevationMethod{name: "sudo"}, elevationMethod{name: "osascript"})
	case "freebsd", "openbsd", "netbsd":
		methods = append(methods,
			elevationMethod{name: "doas"},
			elevationMethod{name: "sudo"},
		)
	}
	return methods
}

func commandWorks(name string, args ...string) bool {
	if !commandAvailable(name) {
		return false
	}
	return exec.Command(name, args...).Run() == nil
}

func doasPermitted() bool {
	return commandWorks("doas", "-n", "true") || commandWorks("doas", "-C", "/etc/doas.conf", "true")
}

func memberOfAnyGroup(names ...string) bool {
	current, err := user.Current()
	if err != nil {
		return false
	}
	groups, err := current.GroupIds()
	if err != nil {
		return false
	}
	for _, groupID := range groups {
		group, err := user.LookupGroupId(groupID)
		if err != nil {
			continue
		}
		for _, name := range names {
			if group.Name == name {
				return true
			}
		}
	}
	return false
}

func graphicalSession() bool {
	if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		return true
	}
	return runtime.GOOS == "darwin" && os.Getenv("TERM_PROGRAM") != "" && os.Getenv("SSH_TTY") == ""
}

func platformGUIConsentAvailable() bool {
	return (runtime.GOOS == "linux" && graphicalSession() && commandAvailable("pkexec")) ||
		(runtime.GOOS == "darwin" && graphicalSession() && commandAvailable("osascript"))
}

func runMacOSAdministratorCommand(args []string) error {
	commandParts := make([]string, len(args))
	for index, arg := range args {
		commandParts[index] = shellQuote(arg)
	}
	shellCommand := "exec " + strings.Join(commandParts, " ")
	appleScript := "do shell script " + appleScriptQuote(shellCommand) + " with administrator privileges"
	cmd := exec.Command("osascript", "-e", appleScript)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func appleScriptQuote(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	return "\"" + value + "\""
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
