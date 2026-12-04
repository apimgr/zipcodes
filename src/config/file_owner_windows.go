//go:build windows

package config

import "os"

func preserveFileOwner(string, os.FileInfo) error { return nil }

func fileOwner(os.FileInfo) (uint32, uint32, bool) { return 0, 0, false }
