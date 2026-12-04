//go:build !windows

package paths

import (
	"os"
)

func isSystemMode() bool { return os.Geteuid() == 0 }
