//go:build !windows

package app

import "os"

func isElevatedAtStart() bool { return os.Geteuid() == 0 }
