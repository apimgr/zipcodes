//go:build gui && windows

package gui

import (
	"os/exec"
	"strings"

	"github.com/gogpu/ui/theme"
)

func systemTheme() *theme.Theme {
	output, err := exec.Command(
		"reg", "query",
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`,
		"/v", "AppsUseLightTheme",
	).Output()
	if err == nil && strings.Contains(strings.ToLower(string(output)), "0x0") {
		return theme.DefaultDark()
	}
	return theme.DefaultLight()
}
