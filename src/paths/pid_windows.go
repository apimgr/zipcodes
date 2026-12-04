//go:build windows

package paths

import (
	"strings"

	"golang.org/x/sys/windows"
)

const processStillActive = 259

func openProcess(pid int) (windows.Handle, error) {
	return windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
}

func isProcessRunning(pid int) bool {
	handle, err := openProcess(pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == processStillActive
}

func isOurProcess(pid int) bool {
	handle, err := openProcess(pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var buffer [windows.MAX_PATH]uint16
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return false
	}
	base := windows.UTF16ToString(buffer[:size])
	if index := strings.LastIndexAny(base, `/\\`); index >= 0 {
		base = base[index+1:]
	}
	return strings.EqualFold(base, ProjectName) || strings.EqualFold(base, ProjectName+".exe")
}
