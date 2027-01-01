package blocklist

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestNewAtDirPinsBlocklistDirectoryTarget(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	link := filepath.Join(root, "blocklists")
	if err := os.Mkdir(first, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(second, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	manager, err := NewAtDir(link, Config{
		Enabled:      true,
		ExtraSources: []Source{{ID: "addresses", Type: "ip", URL: "https://example.test/list", Enabled: true}},
	}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		return []byte("203.0.113.10\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), "addresses"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(first, "addresses.txt")); err != nil {
		t.Fatalf("pinned target did not receive blocklist update: %v", err)
	}
	if _, err := os.Stat(filepath.Join(second, "addresses.txt")); !os.IsNotExist(err) {
		t.Fatalf("retargeted blocklist directory received update: %v", err)
	}
}

func TestSummaryContainsOnlySourceMetadata(t *testing.T) {
	manager, err := New(t.TempDir(), Config{
		Enabled:      true,
		ExtraSources: []Source{{ID: "addresses", Type: "ip", URL: "https://example.test/list", Enabled: true}},
	}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		return []byte("203.0.113.10\n198.51.100.0/24\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), "addresses"); err != nil {
		t.Fatal(err)
	}

	summary := manager.Summary()
	if summary.TotalRules != 2 || len(summary.Sources) != 2 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Sources[0].ID != "addresses" || summary.Sources[0].RuleCount != 2 || summary.Sources[0].UpdatedAt == "" {
		t.Fatalf("address summary = %+v", summary.Sources[0])
	}
	if summary.Sources[1].ID != FireholID || summary.Sources[1].RuleCount != 0 {
		t.Fatalf("unloaded source summary = %+v", summary.Sources[1])
	}
}
