//go:build gui && darwin

package gui

import (
	"os/exec"
	"strings"

	"github.com/gogpu/ui/theme"
)

func systemTheme() *theme.Theme {
	output, err := exec.Command("defaults", "read", "-g", "AppleInterfaceStyle").Output()
	if err == nil && strings.EqualFold(strings.TrimSpace(string(output)), "Dark") {
		return theme.DefaultDark()
	}
	return theme.DefaultLight()
}
