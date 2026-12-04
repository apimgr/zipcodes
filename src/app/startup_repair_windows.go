//go:build windows

package app

import "os"

func startupOwner(os.FileInfo) (int, int, bool) {
	return 0, 0, false
}
