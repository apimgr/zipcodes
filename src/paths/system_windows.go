//go:build windows

package paths

import "golang.org/x/sys/windows"

func isSystemMode() bool { return windows.GetCurrentProcessToken().IsElevated() }
