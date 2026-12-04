//go:build windows

package display

import (
	"os"

	"golang.org/x/sys/windows"
)

func (env *DisplayEnv) detectPlatformDisplay() {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	consoleWindow := kernel32.NewProc("GetConsoleWindow")
	hwnd, _, _ := consoleWindow.Call()
	var sessionID uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID) != nil || sessionID == 0 {
		env.HasDisplay = false
		env.DisplayType = "none"
		return
	}
	if os.Getenv("SESSIONNAME") != "" {
		env.HasDisplay = true
		env.DisplayType = "windows-rdp"
		return
	}
	env.HasDisplay = hwnd != 0
	env.DisplayType = "none"
	if env.HasDisplay {
		env.DisplayType = "windows"
	}
}
