package app

import "sync"

var startupElevation struct {
	sync.Mutex
	set   bool
	value bool
}

// IsElevatedAtStart preserves the process's original elevation after a command
// drops to the service account.
func IsElevatedAtStart() bool {
	startupElevation.Lock()
	defer startupElevation.Unlock()
	if !startupElevation.set {
		startupElevation.value = isElevatedAtStart()
		startupElevation.set = true
	}
	return startupElevation.value
}
