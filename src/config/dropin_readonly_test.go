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
		{name: "owner-readable file is used", mode: 0o444, wantPort: 8123},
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
