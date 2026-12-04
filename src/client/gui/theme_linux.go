//go:build gui && linux

package gui

import (
	"os/exec"
	"strings"

	"github.com/gogpu/ui/theme"
)

func systemTheme() *theme.Theme {
	output, err := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "color-scheme").Output()
	if err == nil && strings.Contains(strings.ToLower(string(output)), "prefer-light") {
		return theme.DefaultLight()
	}
	return theme.DefaultDark()
}
