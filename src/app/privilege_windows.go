//go:build windows

package app

import "golang.org/x/sys/windows"

func isElevatedAtStart() bool { return windows.GetCurrentProcessToken().IsElevated() }

