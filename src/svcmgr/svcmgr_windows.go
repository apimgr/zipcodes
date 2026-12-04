//go:build windows

package svcmgr

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/windows"
)

func terminalAvailable() bool { return term.IsTerminal(os.Stdin.Fd()) }

func platformIsElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

func platformCanElevate() bool {
	return platformGUIConsentAvailable() || terminalAvailable()
}

func platformGUIConsentAvailable() bool {
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID); err != nil || sessionID == 0 {
		return false
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	openDesktop := user32.NewProc("OpenInputDesktop")
	desktop, _, _ := openDesktop.Call(0, 0, 0x0001)
	if desktop == 0 {
		return false
	}
	user32.NewProc("CloseDesktop").Call(desktop)
	return true
}

func platformRunElevated(args []string, language string) error {
	if len(args) == 0 {
		return fmt.Errorf("no command to relaunch")
	}
	if platformGUIConsentAvailable() {
		file, err := windows.UTF16PtrFromString(args[0])
		if err != nil {
			return err
		}
		parameters, err := windows.UTF16PtrFromString(windowsCommandLine(args[1:]))
		if err != nil {
			return err
		}
		verb, err := windows.UTF16PtrFromString("runas")
		if err != nil {
			return err
		}
		workingDirectory, err := os.Getwd()
		if err != nil {
			return err
		}
		workingDirectoryPtr, err := windows.UTF16PtrFromString(workingDirectory)
		if err != nil {
			return err
		}
		return runShellExecuteElevated(verb, file, parameters, workingDirectoryPtr)
	}
	if !terminalAvailable() || !confirmWindowsRunAsFallback(language) {
		return fmt.Errorf("interactive runas fallback was not selected")
	}
	reader := bufio.NewReader(os.Stdin)
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.runas_account_prompt", nil))
	account, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, os.ErrClosed) {
		return err
	}
	account = strings.TrimSpace(account)
	if account == "" || strings.ContainsAny(account, "\r\n\x00") {
		return fmt.Errorf("a valid Windows account name is required")
	}
	commandLine := windowsCommandLine(args)
	cmd := exec.Command("runas.exe", "/user:"+account, commandLine)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instance   windows.Handle
	idList     uintptr
	class      *uint16
	classKey   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}

func runShellExecuteElevated(verb, file, parameters, directory *uint16) error {
	info := shellExecuteInfo{
		mask:       0x00000040,
		verb:       verb,
		file:       file,
		parameters: parameters,
		directory:  directory,
		show:       windows.SW_SHOWNORMAL,
	}
	info.size = uint32(unsafe.Sizeof(info))
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	if err := shell32.Load(); err != nil {
		return err
	}
	result, _, callErr := shell32.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if result == 0 {
		if callErr != syscall.Errno(0) {
			return callErr
		}
		return fmt.Errorf("Windows ShellExecuteEx failed")
	}
	if info.process == 0 {
		return fmt.Errorf("Windows did not return the elevated process handle")
	}
	_, waitErr := windows.WaitForSingleObject(info.process, windows.INFINITE)
	var exitCode uint32
	exitErr := windows.GetExitCodeProcess(info.process, &exitCode)
	closeErr := windows.CloseHandle(info.process)
	if waitErr != nil {
		return waitErr
	}
	if exitErr != nil {
		return exitErr
	}
	if closeErr != nil {
		return closeErr
	}
	if exitCode != 0 {
		return fmt.Errorf("elevated service command exited with status %d", exitCode)
	}
	return nil
}

func confirmWindowsRunAsFallback(language string) bool {
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.runas_fallback_prompt", nil))
	var answer string
	if _, err := fmt.Fscanln(os.Stdin, &answer); err != nil {
		return false
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes" || answer == affirmativeTranslation(language)
}

func windowsCommandLine(args []string) string {
	quoted := make([]string, len(args))
	for index, arg := range args {
		quoted[index] = quoteWindowsArgument(arg)
	}
	return strings.Join(quoted, " ")
}

func quoteWindowsArgument(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\n\v\"") {
		return value
	}
	var result strings.Builder
	result.WriteByte('"')
	backslashes := 0
	for _, character := range value {
		if character == '\\' {
			backslashes++
			continue
		}
		if character == '"' {
			result.WriteString(strings.Repeat("\\", backslashes*2+1))
			result.WriteRune(character)
			backslashes = 0
			continue
		}
		result.WriteString(strings.Repeat("\\", backslashes))
		result.WriteRune(character)
		backslashes = 0
	}
	result.WriteString(strings.Repeat("\\", backslashes*2))
	result.WriteByte('"')
	return result.String()
}
