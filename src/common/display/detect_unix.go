//go:build !windows

package display

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func (env *DisplayEnv) detectPlatformDisplay() {
	if waylandDisplay := os.Getenv("WAYLAND_DISPLAY"); waylandDisplay != "" {
		env.HasDisplay = true
		env.DisplayType = "wayland"
		return
	}
	if display := os.Getenv("DISPLAY"); display != "" {
		env.HasDisplay = true
		env.DisplayType = "x11"
		return
	}
	if runtime.GOOS == "darwin" && !env.IsSSH && os.Getenv("__CFBundleIdentifier") != "" {
		env.HasDisplay = true
		env.DisplayType = "macos"
		return
	}
	if runtime.GOOS == "darwin" && !env.IsSSH {
		if output, err := exec.Command("launchctl", "managername").Output(); err == nil && strings.Contains(string(output), "Aqua") {
			env.HasDisplay = true
			env.DisplayType = "macos"
			return
		}
	}
	env.HasDisplay = false
	env.DisplayType = "none"
}
