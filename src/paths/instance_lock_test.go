package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInstanceLockAllowsSharedStartsAndExclusiveUpgrade(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "config")
	first, err := AcquireInstanceLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := first.Close(); err != nil {
			t.Errorf("close first instance lock: %v", err)
		}
	}()
	second, err := AcquireInstanceLock(configDir)
	if err != nil {
		t.Fatalf("second shared start was rejected: %v", err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close second instance lock: %v", err)
		}
	}()

	if upgraded, err := first.TryUpgrade(); err != nil || upgraded {
		t.Fatalf("upgrade with another shared start = %t, %v; want unavailable", upgraded, err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	resetLock, err := AcquireInstanceLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resetLock.Close(); err != nil {
			t.Errorf("close reset instance lock: %v", err)
		}
	}()
	if upgraded, err := resetLock.TryUpgrade(); err != nil || !upgraded || !resetLock.Exclusive() {
		t.Fatalf("exclusive upgrade without a peer = %t, %v; exclusive=%t", upgraded, err, resetLock.Exclusive())
	}
	if _, err := AcquireInstanceLock(configDir); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("shared start while reset lock is exclusive returned %v", err)
	}
	if err := resetLock.Downgrade(); err != nil {
		t.Fatal(err)
	}
	if !resetLock.locked || resetLock.Exclusive() {
		t.Fatal("completed reset lock was not downgraded to shared mode")
	}
}

func TestInstanceLockCreatesPrivateRegularFile(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "config")
	lock, err := AcquireInstanceLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			t.Errorf("close instance lock: %v", err)
		}
	}()
	path := filepath.Join(configDir, "instance.lock")
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("instance lock has mode %s, want regular file", info.Mode())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("instance lock mode = %04o, want 0600", info.Mode().Perm())
	}
}
