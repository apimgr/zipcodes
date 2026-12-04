package blocklist

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fetcherFunc func(context.Context, string) ([]byte, error)

func (fetch fetcherFunc) Fetch(ctx context.Context, target string) ([]byte, error) {
	return fetch(ctx, target)
}

func TestValidateSourceFormatsAndIDs(t *testing.T) {
	valid := []Source{
		{ID: "plain-domain", Type: "domain", URL: "https://example.test/plain", Format: FormatPlain},
		{ID: "cidr-v2", Type: "ip", URL: "https://example.test/cidr", Format: FormatCIDR},
		{ID: "hosts_feed", Type: "ip", URL: "https://example.test/hosts", Format: FormatHosts},
		{ID: "default-format", Type: "domain", URL: "https://example.test/auto"},
		{ID: strings.Repeat("a", 64), Type: "ip", URL: "https://example.test/long", Format: FormatPlain},
	}
	if err := Validate(valid); err != nil {
		t.Fatalf("valid blocklist source contract rejected: %v", err)
	}
	for _, source := range []Source{
		{ID: "-bad", Type: "ip", URL: "https://example.test/list"},
		{ID: strings.Repeat("a", 65), Type: "ip", URL: "https://example.test/list"},
		{ID: "bad-format", Type: "domain", URL: "https://example.test/list", Format: "unknown"},
		{ID: "cidr-domain", Type: "domain", URL: "https://example.test/list", Format: FormatCIDR},
		{ID: "hosts-domain", Type: "domain", URL: "https://example.test/list", Format: FormatHosts},
	} {
		if err := Validate([]Source{source}); err == nil {
			t.Errorf("invalid blocklist source was accepted: %+v", source)
		}
	}
}

func TestCIDRAndHostsFormatsParseTheirDeclaredLineLayouts(t *testing.T) {
	tests := []struct {
		name    string
		source  Source
		body    string
		valid   int
		skipped int
		query   string
	}{
		{
			name:   "cidr accepts addresses and prefixes",
			source: Source{ID: "cidr-feed", Type: "ip", URL: "https://example.test/cidr", Format: FormatCIDR, Enabled: true},
			body:   "203.0.113.0/24\n203.0.113.9\n203.0.113.10#inline comment\n203.0.113.11;inline comment\n",
			valid:  4, query: "203.0.113.9",
		},
		{
			name:   "hosts uses the address column and rejects prefixes",
			source: Source{ID: "hosts-feed", Type: "ip", URL: "https://example.test/hosts", Format: FormatHosts, Enabled: true},
			body:   "198.51.100.8 blocked.example alias.example # comment\n198.51.100.0/24 bad.example\n198.51.100.9#inline comment\n",
			valid:  2, skipped: 1, query: "198.51.100.8",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager, err := New(t.TempDir(), Config{Enabled: true, ExtraSources: []Source{test.source}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
				return []byte(test.body), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.UpdateSource(context.Background(), test.source.ID); err != nil {
				t.Fatal(err)
			}
			status := manager.Statuses()[test.source.ID]
			if status.ValidEntries != test.valid || status.Skipped != test.skipped {
				t.Fatalf("parsed status = %+v, want valid=%d skipped=%d", status, test.valid, test.skipped)
			}
			if matches := manager.MatchIP(test.query); len(matches) != 1 || matches[0] != test.source.ID {
				t.Fatalf("MatchIP(%q) = %v, want %q", test.query, matches, test.source.ID)
			}
		})
	}
}

func TestIPv4MappedEntriesStillHonorTrustedRanges(t *testing.T) {
	source := Source{ID: "mapped-feed", Type: "ip", URL: "https://example.test/list", Format: FormatPlain, Enabled: true}
	manager, err := New(t.TempDir(), Config{Enabled: true, ExtraSources: []Source{source}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		return []byte("::ffff:10.0.0.1\n::ffff:8.8.8.8\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), source.ID); err != nil {
		t.Fatal(err)
	}
	status := manager.Statuses()[source.ID]
	if status.ValidEntries != 1 || status.Skipped != 1 {
		t.Fatalf("mapped-address status = %+v, want only the private mapped address skipped", status)
	}
	if matches := manager.MatchIP("10.0.0.1"); len(matches) != 0 {
		t.Fatalf("private IPv4-mapped address was loaded: %v", matches)
	}
	if matches := manager.MatchIP("8.8.8.8"); len(matches) != 1 || matches[0] != source.ID {
		t.Fatalf("public IPv4-mapped address matches = %v, want %q", matches, source.ID)
	}
}

func TestIPv6UnspecifiedAddressIsSkippedAcrossIPFormats(t *testing.T) {
	for _, format := range []string{FormatPlain, FormatHosts} {
		t.Run(string(format), func(t *testing.T) {
			source := Source{ID: "unspecified-feed", Type: "ip", URL: "https://example.test/list", Format: format, Enabled: true}
			manager, err := New(t.TempDir(), Config{Enabled: true, ExtraSources: []Source{source}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
				return []byte("::\n2001:4860:4860::8888\n"), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.UpdateSource(context.Background(), source.ID); err != nil {
				t.Fatal(err)
			}
			status := manager.Statuses()[source.ID]
			if status.ValidEntries != 1 || status.Skipped != 1 {
				t.Fatalf("unspecified-address status = %+v, want valid=1 skipped=1", status)
			}
			if matches := manager.MatchIP("::"); len(matches) != 0 {
				t.Fatalf("unspecified IPv6 address was loaded: %v", matches)
			}
			if matches := manager.MatchIP("2001:4860:4860::8888"); len(matches) != 1 || matches[0] != source.ID {
				t.Fatalf("public IPv6 address matches = %v, want %q", matches, source.ID)
			}
		})
	}
}

func TestBlocklistUpdateThrottleCanBeForcedAndRecordsOversizeCode(t *testing.T) {
	var calls int
	manager, err := New(t.TempDir(), Config{Enabled: true, AutoUpdate: true, ExtraSources: []Source{{
		ID: "addresses", Type: "ip", URL: "https://example.test/list", Enabled: true,
	}}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		calls++
		if calls == 2 {
			return nil, ErrTooLarge
		}
		return []byte("203.0.113.10\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return now }
	if err := manager.UpdateSource(context.Background(), "addresses"); err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), "addresses"); !errors.Is(err, ErrUpdateThrottled) {
		t.Fatalf("second update error = %v, want throttle", err)
	}
	if calls != 1 {
		t.Fatalf("fetch calls after throttled update = %d, want 1", calls)
	}
	if err := manager.UpdateSourceForce(context.Background(), "addresses", true); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("forced update error = %v, want oversized response", err)
	}
	status := manager.Statuses()["addresses"]
	if status.LastError != "too_large" || !status.Loaded {
		t.Fatalf("oversized update status = %+v, want last_error=too_large with prior copy loaded", status)
	}
	encoded, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"last_error":"too_large"`) {
		t.Fatalf("serialized source status = %s, want stable last_error field", encoded)
	}
	if matches := manager.MatchIP("203.0.113.10"); len(matches) != 1 {
		t.Fatalf("oversized update discarded previous list: %v", matches)
	}
	if err := manager.UpdateSource(context.Background(), "addresses"); !errors.Is(err, ErrUpdateThrottled) {
		t.Fatalf("post-failure update error = %v, want throttle", err)
	}
	now = now.Add(UpdateInterval)
	if err := manager.UpdateSource(context.Background(), "addresses"); err != nil {
		t.Fatalf("update after interval: %v", err)
	}
	if got := manager.Statuses()["addresses"].LastError; got != "" {
		t.Fatalf("last_error after successful update = %q, want empty", got)
	}
}

func TestDomainNormalizationAndWildcardBoundary(t *testing.T) {
	manager, err := New(t.TempDir(), Config{Enabled: true, ExtraSources: []Source{{ID: "domains", Type: "domain", URL: "https://example.test/list", Enabled: true}}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		return []byte("example.com\n*.bad.example\n*.co.uk\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), "domains"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"https://EXAMPLE.com.:443/path", "person@example.com", "https://sub.bad.example/path"} {
		if got := manager.MatchDomain(target); len(got) != 1 || got[0] != "domains" {
			t.Errorf("MatchDomain(%q) = %v", target, got)
		}
	}
	if got := manager.MatchDomain("https://bad.example/path"); len(got) != 0 {
		t.Errorf("wildcard matched apex: %v", got)
	}
	loaded, err := os.ReadFile(filepath.Join(manager.dir, "domains.txt"))
	if err != nil || len(loaded) == 0 {
		t.Fatalf("source was not persisted: %v", err)
	}
	if statuses := manager.Statuses(); statuses["domains"].Skipped != 1 {
		t.Errorf("public suffix wildcard skip count = %d", statuses["domains"].Skipped)
	}
}

func TestFailedBlocklistUpdateKeepsLastGoodSnapshot(t *testing.T) {
	dataDir := t.TempDir()
	fail := false
	manager, err := New(dataDir, Config{Enabled: true, AutoUpdate: true, ExtraSources: []Source{{ID: "addresses", Type: "ip", URL: "https://example.test/list", Enabled: true}}}, fetcherFunc(func(context.Context, string) ([]byte, error) {
		if fail {
			return nil, errors.New("upstream unavailable")
		}
		return []byte("203.0.113.10\n10.0.0.0/8\n"), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateSource(context.Background(), "addresses"); err != nil {
		t.Fatal(err)
	}
	if matches := manager.MatchIP("203.0.113.10"); len(matches) != 1 {
		t.Fatalf("expected loaded public address to match, got %v", matches)
	}
	if matches := manager.MatchIP("10.1.2.3"); len(matches) != 0 {
		t.Fatalf("private range should be skipped, got %v", matches)
	}
	fail = true
	if err := manager.UpdateSourceForce(context.Background(), "addresses", true); err == nil {
		t.Fatal("expected upstream error")
	}
	if matches := manager.MatchIP("203.0.113.10"); len(matches) != 1 {
		t.Fatalf("failed update discarded last good data: %v", matches)
	}
}

func TestHTTPFetcherRejectsNonHTTPSAndEnforcesSize(t *testing.T) {
	if _, err := (HTTPFetcher{}).Fetch(context.Background(), "http://example.test/list"); err == nil {
		t.Fatal("expected HTTP URL rejection")
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("too large")) }))
	defer server.Close()
	if _, err := (HTTPFetcher{Client: server.Client(), MaxBytes: 3}).Fetch(context.Background(), server.URL); err == nil {
		t.Fatal("expected response size rejection")
	}
}

func TestHTTPFetcherBoundsGzipTransferAndDecodedBytesIndependently(t *testing.T) {
	plain := bytes.Repeat([]byte("203.0.113.42\n"), 64)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(compressed.Bytes())
	}))
	defer server.Close()

	t.Run("transfer limit", func(t *testing.T) {
		_, err := (HTTPFetcher{
			Client: server.Client(), MaxTransferBytes: int64(compressed.Len() - 1), MaxDecompressedBytes: int64(len(plain)),
		}).Fetch(context.Background(), server.URL)
		if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "transferred") {
			t.Fatalf("Fetch error = %v, want transferred-size rejection", err)
		}
	})

	t.Run("decompressed limit", func(t *testing.T) {
		_, err := (HTTPFetcher{
			Client: server.Client(), MaxTransferBytes: int64(compressed.Len()), MaxDecompressedBytes: int64(len(plain) - 1),
		}).Fetch(context.Background(), server.URL)
		if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "decompressed") {
			t.Fatalf("Fetch error = %v, want decompressed-size rejection", err)
		}
	})

	t.Run("within both limits", func(t *testing.T) {
		got, err := (HTTPFetcher{
			Client: server.Client(), MaxTransferBytes: int64(compressed.Len()), MaxDecompressedBytes: int64(len(plain)),
		}).Fetch(context.Background(), server.URL)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("decoded response length = %d, want %d", len(got), len(plain))
		}
	})
}
