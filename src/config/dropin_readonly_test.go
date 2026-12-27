package config

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeDropInReadOnlyFallback(t *testing.T) {
	for _, test := range []struct {
		name     string
		mode     os.FileMode
		wantPort int
	}{
		{name: "owner-readable file is used", mode: 0o400, wantPort: 8123},
		{name: "group-readable file is ignored", mode: 0o644},
		{name: "group-writable file is ignored", mode: 0o664},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "server.d")
			if err := os.Mkdir(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(directory, "server.yml")
			if err := os.WriteFile(path, []byte("server:\n  port: 8123\n"), test.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, test.mode); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			previousWriter := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previousWriter)
			values := map[string]any{}
			err := mergeDropInConfigWithFileChmod(values, map[string]any{}, directory, true, func(target string, mode os.FileMode) error {
				if filepath.Clean(target) == filepath.Clean(directory) {
					return os.Chmod(target, mode)
				}
				return errors.New("read-only mount")
			})
			if err != nil {
				t.Fatal(err)
			}
			server, _ := values["server"].(map[string]any)
			gotPort, _ := server["port"].(int)
			if gotPort != test.wantPort {
				t.Fatalf("merged port = %d, want %d", gotPort, test.wantPort)
			}
			if test.wantPort != 0 && !strings.Contains(logs.String(), path) {
				t.Fatalf("read-only warning does not name the path: %s", logs.String())
			}
		})
	}
}

func TestMergeDropInsRejectsUnprivateReadOnlyDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "server.d")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 8123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	var logs bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	err := mergeDropInConfigWithFileChmod(values, map[string]any{}, directory, true, func(target string, mode os.FileMode) error {
		if filepath.Clean(target) == filepath.Clean(directory) {
			return errors.New("read-only configuration mount")
		}
		return os.Chmod(target, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	if server, ok := values["server"].(map[string]any); ok {
		t.Fatalf("read-only unprivate directory contributed settings: %#v", server)
	}
	if !strings.Contains(logs.String(), "could not be secured") {
		t.Fatalf("unprivate directory rejection was not logged: %s", logs.String())
	}
}

func TestMergeDropInsFromReadOnlyDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "server.d")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 8123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	values := map[string]any{}
	err := mergeDropInConfigWithFileChmod(values, map[string]any{}, directory, true, func(target string, mode os.FileMode) error {
		if filepath.Clean(target) == filepath.Clean(directory) {
			return errors.New("read-only configuration mount")
		}
		return os.Chmod(target, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	server, _ := values["server"].(map[string]any)
	if port, _ := server["port"].(int); port != 8123 {
		t.Fatalf("merged port = %d, want read-only drop-in value 8123", port)
	}
	if !strings.Contains(logs.String(), directory) {
		t.Fatalf("read-only directory warning omits path %q: %s", directory, logs.String())
	}
}

func TestMergeSymlinkedDropInReadsWithoutChangingTarget(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "server.d")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(filepath.Dir(directory), "managed-config")
	if err := os.WriteFile(target, []byte("server:\n  port: 8123\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	dropin := filepath.Join(directory, "10-managed.yml")
	if err := os.Symlink(target, dropin); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	var chmodTargets []string
	values := map[string]any{}
	err := mergeDropInConfigWithFileChmod(values, map[string]any{}, directory, true, func(path string, mode os.FileMode) error {
		chmodTargets = append(chmodTargets, filepath.Clean(path))
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	server, _ := values["server"].(map[string]any)
	if port, _ := server["port"].(int); port != 8123 {
		t.Fatalf("merged port = %d, want read-only symlink value 8123", port)
	}
	for _, changedPath := range chmodTargets {
		if changedPath == filepath.Clean(target) {
			t.Fatal("drop-in loader attempted to change the symlink target mode")
		}
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("symlink target mode = %v, want unchanged 0400", info.Mode().Perm())
	}
}
