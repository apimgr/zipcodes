package blocklist

import (
	"context"
	"testing"
)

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
