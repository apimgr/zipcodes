package paths

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func dropInTestDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv("PROJECT_TMP_DIR")
	if root == "" {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			t.Fatal("project module path is unavailable")
		}
		parts := strings.Split(info.Main.Path, "/")
		if len(parts) < 2 {
			t.Fatalf("unexpected project module path %q", info.Main.Path)
		}
		tempRoot := os.Getenv("TMPDIR")
		if tempRoot == "" {
			tempRoot = filepath.Join(os.Getenv("HOME"), ".local", "tmp")
		}
		root = filepath.Join(tempRoot, parts[len(parts)-2], parts[len(parts)-1])
	}
	runs := filepath.Join(root, "runs")
	if err := os.MkdirAll(runs, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(runs, filepath.Base(root)+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Errorf("remove test run directory: %v", err)
		}
	})
	return directory
}

func TestResolveConfigDropInDirUsesOnlyCanonicalPath(t *testing.T) {
	configDir := filepath.Join(dropInTestDir(t), "config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(configDir, "server.d")
	if got := ResolveConfigDropInDir(configDir); got != want {
		t.Fatalf("resolved directory = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("resolver created server.d: %v", err)
	}

	ignored := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(ignored, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("server:\n  port: 8123\n")
	if err := os.WriteFile(filepath.Join(ignored, "operator.yml"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDropInDir(configDir); got != want {
		t.Fatalf("unsupported yaml.d path changed resolution to %q", got)
	}
	got, err := os.ReadFile(filepath.Join(ignored, "operator.yml"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("unsupported yaml.d content changed: %q, %v", got, err)
	}
}

func TestResolveConfigDropInDirKeepsCanonicalPathWhenBothExist(t *testing.T) {
	configDir := filepath.Join(dropInTestDir(t), "config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"yaml.d", "server.d"} {
		if err := os.Mkdir(filepath.Join(configDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	want := filepath.Join(configDir, "server.d")
	if got := ResolveConfigDropInDir(configDir); got != want {
		t.Fatalf("canonical directory lost precedence: %q", got)
	}
	if _, err := os.Stat(filepath.Join(configDir, "yaml.d")); err != nil {
		t.Fatalf("unsupported yaml.d directory was modified: %v", err)
	}
}
