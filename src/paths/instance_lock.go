package paths

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

// InstanceLock holds the config-directory advisory lock for one server start.
type InstanceLock struct {
	lock      *flock.Flock
	exclusive bool
	locked    bool
}

// AcquireInstanceLock creates the private lock file if needed and takes a shared lock.
func AcquireInstanceLock(configDir string) (*InstanceLock, error) {
	resolvedDir, err := ResolveAppFileTarget(configDir)
	if err != nil {
		return nil, fmt.Errorf("resolve configuration directory for instance lock: %w", err)
	}
	if err := os.MkdirAll(resolvedDir, 0o700); err != nil {
		return nil, fmt.Errorf("create configuration directory for instance lock: %w", err)
	}
	path, err := ResolveAppFileTarget(filepath.Join(resolvedDir, "instance.lock"))
	if err != nil {
		return nil, fmt.Errorf("resolve instance lock file: %w", err)
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("instance lock path is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect instance lock file: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close instance lock file: %w", err)
	}
	if err := SecurePrivatePath(path, false, IsSystemMode(), "zipcodes"); err != nil {
		return nil, fmt.Errorf("secure instance lock file: %w", err)
	}
	lock := flock.New(path)
	acquired, err := lock.TryRLock()
	if err != nil {
		return nil, fmt.Errorf("acquire shared instance lock: %w", err)
	}
	if !acquired {
		return nil, ErrAlreadyRunning
	}
	return &InstanceLock{lock: lock, locked: true}, nil
}

// TryUpgrade switches the shared lock to exclusive without waiting behind another start.
func (l *InstanceLock) TryUpgrade() (bool, error) {
	if l == nil || l.lock == nil || !l.locked {
		return false, fmt.Errorf("instance lock is not held")
	}
	if l.exclusive {
		return true, nil
	}
	if err := l.lock.Unlock(); err != nil {
		l.locked = false
		return false, fmt.Errorf("release shared instance lock: %w", err)
	}
	l.locked = false
	acquired, err := l.lock.TryLock()
	if err != nil {
		return false, fmt.Errorf("acquire exclusive instance lock: %w", err)
	}
	if acquired {
		l.locked = true
		l.exclusive = true
	}
	return acquired, nil
}

// Exclusive reports whether this start currently holds the reset lock exclusively.
func (l *InstanceLock) Exclusive() bool {
	return l != nil && l.locked && l.exclusive
}

// Downgrade returns a completed reset's lock to shared mode for normal runtime.
func (l *InstanceLock) Downgrade() error {
	if l == nil || l.lock == nil || !l.locked || !l.exclusive {
		return nil
	}
	if err := l.lock.Unlock(); err != nil {
		l.locked = false
		return fmt.Errorf("release exclusive instance lock: %w", err)
	}
	l.locked = false
	if err := l.lock.RLock(); err != nil {
		return fmt.Errorf("reacquire shared instance lock: %w", err)
	}
	l.locked = true
	l.exclusive = false
	return nil
}

// Close releases the shared or exclusive advisory lock.
func (l *InstanceLock) Close() error {
	if l == nil || l.lock == nil || !l.locked {
		return nil
	}
	l.locked = false
	return l.lock.Unlock()
}
