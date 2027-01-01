// Package blocklist loads and matches operator configured threat lists.
package blocklist

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
)

const (
	FireholID            = "firehol_level1"
	FireholURL           = "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset"
	MaxAge               = 72 * time.Hour
	UpdateInterval       = time.Hour
	MaxTransferBytes     = int64(64 << 20)
	MaxDecompressedBytes = int64(256 << 20)
	FormatAuto           = "auto"
	FormatPlain          = "plain"
	FormatCIDR           = "cidr"
	FormatHosts          = "hosts"
)

var ErrTooLarge = errors.New("blocklist download exceeds size limit")

var ErrUpdateThrottled = errors.New("blocklist source update is throttled")

// Source describes a configured list. The built-in Firehol source is added automatically.
type Source struct {
	ID      string `yaml:"id" json:"id"`
	Type    string `yaml:"type" json:"type"`
	URL     string `yaml:"url" json:"url"`
	Format  string `yaml:"format" json:"format"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

// Config contains blocklist settings independent of the application's config package.
type Config struct {
	Enabled       bool
	AutoUpdate    bool
	Action        string
	RejectMessage string
	LogBlocked    bool
	ExtraSources  []Source
	TrustedRanges []string
}

// Fetcher is injectable so callers can control network behavior and tests can use fixtures.
type Fetcher interface {
	Fetch(context.Context, string) ([]byte, error)
}

// HTTPFetcher performs bounded HTTPS requests using its configured client.
type HTTPFetcher struct {
	Client               *http.Client
	MaxBytes             int64
	MaxTransferBytes     int64
	MaxDecompressedBytes int64
}

func (f HTTPFetcher) Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("blocklist URL must be HTTPS")
	}
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	clientCopy := *client
	priorRedirect := clientCopy.CheckRedirect
	clientCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errors.New("blocklist redirects must use HTTPS")
		}
		if priorRedirect != nil {
			return priorRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("too many blocklist redirects")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := clientCopy.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("blocklist fetch returned %s", resp.Status)
	}
	transferLimit := f.MaxTransferBytes
	decodedLimit := f.MaxDecompressedBytes
	if f.MaxBytes > 0 {
		transferLimit, decodedLimit = f.MaxBytes, f.MaxBytes
	}
	if transferLimit <= 0 {
		transferLimit = MaxTransferBytes
	}
	if decodedLimit <= 0 {
		decodedLimit = MaxDecompressedBytes
	}
	counted := &countingReader{reader: io.LimitReader(resp.Body, transferLimit+1)}
	var decoded io.Reader = counted
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" {
		if encoding != "gzip" {
			return nil, fmt.Errorf("unsupported blocklist content encoding %q", encoding)
		}
		reader, err := gzip.NewReader(counted)
		if err != nil {
			if counted.count > transferLimit {
				return nil, fmt.Errorf("%w: transferred response", ErrTooLarge)
			}
			return nil, fmt.Errorf("read compressed blocklist: %w", err)
		}
		defer func() { _ = reader.Close() }()
		decoded = reader
	}
	b, readErr := io.ReadAll(io.LimitReader(decoded, decodedLimit+1))
	if counted.count > transferLimit {
		return nil, fmt.Errorf("%w: transferred response", ErrTooLarge)
	}
	if int64(len(b)) > decodedLimit {
		return nil, fmt.Errorf("%w: decompressed response", ErrTooLarge)
	}
	if readErr != nil {
		return nil, fmt.Errorf("read blocklist response: %w", readErr)
	}
	return b, nil
}

type countingReader struct {
	reader io.Reader
	count  int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.count += int64(n)
	return n, err
}

// Status reports per-source loading and freshness information.
type Status struct {
	ID           string
	Type         string
	Loaded       bool
	LastUpdated  time.Time
	Stale        bool
	ValidEntries int
	Skipped      int
	Err          error
	LastError    string `json:"last_error,omitempty"`
}

type parsedList struct {
	ipEntries []netip.Prefix
	domains   []domainEntry
	status    Status
}

type domainEntry struct {
	name     string
	wildcard bool
}

// Manager owns the in-memory snapshot and persistent source files.
type Manager struct {
	mu       sync.RWMutex
	updateMu sync.Mutex
	dir      string
	cfg      Config
	fetcher  Fetcher
	sources  map[string]Source
	loaded   map[string]parsedList
	trusted  []netip.Prefix
	now      func() time.Time
	attempts map[string]time.Time
}

var sourceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate checks source identity, type and URL constraints.
func Validate(sources []Source) error {
	seen := map[string]bool{FireholID: true}
	for _, src := range sources {
		if !sourceIDPattern.MatchString(src.ID) || seen[src.ID] {
			return fmt.Errorf("invalid or duplicate blocklist source id %q", src.ID)
		}
		seen[src.ID] = true
		if src.Type != "ip" && src.Type != "domain" {
			return fmt.Errorf("blocklist source %q has invalid type %q", src.ID, src.Type)
		}
		format := src.Format
		if format == "" {
			format = FormatAuto
		}
		switch format {
		case FormatAuto, FormatPlain:
		case FormatCIDR, FormatHosts:
			if src.Type != "ip" {
				return fmt.Errorf("blocklist source %q format %q requires type ip", src.ID, format)
			}
		default:
			return fmt.Errorf("blocklist source %q has invalid format %q", src.ID, format)
		}
		u, err := url.Parse(src.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("blocklist source %q URL must use HTTPS", src.ID)
		}
	}
	return nil
}

// New creates a manager. The data directory is supplied by the caller (normally data_dir).
func New(dataDir string, cfg Config, fetcher Fetcher) (*Manager, error) {
	return NewAtDir(filepath.Join(dataDir, "security", "blocklists"), cfg, fetcher)
}

// NewAtDir creates a manager with a pinned blocklist directory target.
func NewAtDir(directory string, cfg Config, fetcher Fetcher) (*Manager, error) {
	resolvedDirectory, err := projectpaths.ResolveAppFileTarget(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve blocklist directory %s: %w", directory, err)
	}
	if filepath.Clean(directory) != filepath.Clean(resolvedDirectory) {
		log.Printf("INFO: resolved app path %s -> %s", directory, resolvedDirectory)
	}
	return NewAtResolvedDir(resolvedDirectory, cfg, fetcher)
}

// NewAtResolvedDir creates a manager using a target resolved by the caller.
func NewAtResolvedDir(directory string, cfg Config, fetcher Fetcher) (*Manager, error) {
	cfg.ExtraSources = append([]Source(nil), cfg.ExtraSources...)
	for index := range cfg.ExtraSources {
		if cfg.ExtraSources[index].Format == "" {
			cfg.ExtraSources[index].Format = FormatAuto
		}
	}
	if err := Validate(cfg.ExtraSources); err != nil {
		return nil, err
	}
	if cfg.Action == "" {
		cfg.Action = "reject"
	}
	if cfg.Action != "reject" && cfg.Action != "drop" {
		return nil, fmt.Errorf("invalid blocklist action %q", cfg.Action)
	}
	if fetcher == nil {
		fetcher = HTTPFetcher{}
	}
	root := filepath.Clean(directory)
	trusted := make([]netip.Prefix, 0, len(cfg.TrustedRanges)+8)
	for _, raw := range append(append([]string(nil), fixedSafeRanges...), cfg.TrustedRanges...) {
		if p, err := parsePrefix(raw); err == nil {
			trusted = append(trusted, p)
		}
	}
	sources := make(map[string]Source, len(cfg.ExtraSources)+1)
	sources[FireholID] = Source{ID: FireholID, Type: "ip", URL: FireholURL, Enabled: true}
	for _, src := range cfg.ExtraSources {
		sources[src.ID] = src
	}
	return &Manager{dir: root, cfg: cfg, fetcher: fetcher, sources: sources, loaded: make(map[string]parsedList), trusted: trusted, now: time.Now, attempts: make(map[string]time.Time)}, nil
}

// Load reads each source's last good file and timestamp without requiring network access.
func (m *Manager) Load() map[string]Status {
	out := make(map[string]Status, len(m.sources))
	for id, src := range m.sources {
		if !src.Enabled || !m.cfg.Enabled {
			continue
		}
		path := filepath.Join(m.dir, id+".txt")
		b, err := os.ReadFile(path)
		if err == nil {
			var list parsedList
			list, err = m.parse(src, b)
			if err == nil {
				list.status.Loaded = true
				list.status.LastUpdated = readUpdated(filepath.Join(m.dir, id+".last_updated"))
				list.status.Stale = list.status.LastUpdated.IsZero() || m.now().Sub(list.status.LastUpdated) > MaxAge
				m.mu.Lock()
				m.loaded[id] = list
				m.mu.Unlock()
				out[id] = list.status
				continue
			}
		}
		out[id] = Status{ID: id, Type: src.Type, Err: err}
	}
	return out
}

// UpdateSource downloads, validates, then atomically replaces one source and its timestamp.
func (m *Manager) UpdateSource(ctx context.Context, id string) error {
	return m.UpdateSourceForce(ctx, id, false)
}

// UpdateSourceForce downloads one source. force bypasses only the per-source interval.
func (m *Manager) UpdateSourceForce(ctx context.Context, id string, force bool) error {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	src, ok := m.sources[id]
	if !ok || !src.Enabled || !m.cfg.Enabled {
		return fmt.Errorf("blocklist source %q is not enabled", id)
	}
	now := m.now()
	m.mu.Lock()
	lastAttempt := m.attempts[id]
	if !force && !lastAttempt.IsZero() && now.Sub(lastAttempt) < UpdateInterval {
		m.mu.Unlock()
		return ErrUpdateThrottled
	}
	m.attempts[id] = now
	m.mu.Unlock()
	b, err := m.fetcher.Fetch(ctx, src.URL)
	if err != nil {
		return m.recordError(id, src, err)
	}
	list, err := m.parse(src, b)
	if err != nil {
		return m.recordError(id, src, err)
	}
	if err := os.MkdirAll(m.dir, 0o750); err != nil {
		return m.recordError(id, src, err)
	}
	if err := atomicWrite(filepath.Join(m.dir, id+".txt"), b); err != nil {
		return m.recordError(id, src, err)
	}
	updated := m.now().UTC().Format(time.RFC3339)
	if err := atomicWrite(filepath.Join(m.dir, id+".last_updated"), []byte(updated+"\n")); err != nil {
		return m.recordError(id, src, err)
	}
	list.status.Loaded = true
	list.status.LastUpdated = m.now()
	list.status.LastError = ""
	list.status.Err = nil
	m.mu.Lock()
	m.loaded[id] = list
	m.mu.Unlock()
	return nil
}

// UpdateMissing downloads enabled sources that have no usable loaded copy.
// It is used for the required first-run bootstrap even when recurring updates are disabled.
func (m *Manager) UpdateMissing(ctx context.Context) map[string]error {
	out := make(map[string]error)
	if !m.cfg.Enabled {
		return out
	}
	statuses := m.Statuses()
	for id, src := range m.sources {
		if !src.Enabled || statuses[id].Loaded {
			continue
		}
		out[id] = m.UpdateSource(ctx, id)
	}
	return out
}

// UpdateForced refreshes every enabled source regardless of auto_update or the hourly interval.
func (m *Manager) UpdateForced(ctx context.Context) map[string]error {
	out := make(map[string]error)
	if !m.cfg.Enabled {
		return out
	}
	for id, src := range m.sources {
		if src.Enabled {
			out[id] = m.UpdateSourceForce(ctx, id, true)
		}
	}
	return out
}

// Update attempts every enabled source independently and returns per-source errors.
func (m *Manager) Update(ctx context.Context) map[string]error {
	out := make(map[string]error)
	if !m.cfg.Enabled || !m.cfg.AutoUpdate {
		return out
	}
	for id, src := range m.sources {
		if src.Enabled {
			out[id] = m.UpdateSource(ctx, id)
		}
	}
	return out
}

func (m *Manager) recordError(id string, src Source, err error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.loaded[id]
	list.status.ID, list.status.Type, list.status.Err = id, src.Type, err
	if errors.Is(err, ErrTooLarge) {
		list.status.LastError = "too_large"
	} else {
		list.status.LastError = ""
	}
	m.loaded[id] = list
	return err
}

// MatchIP reports the IDs of enabled loaded sources matching the supplied IP address.
func (m *Manager) MatchIP(value string) []string {
	ip, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		if host, _, splitErr := net.SplitHostPort(value); splitErr == nil {
			ip, err = netip.ParseAddr(host)
		}
	}
	if err != nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var matches []string
	for id, list := range m.loaded {
		if !list.status.Loaded || !m.sources[id].Enabled || m.sources[id].Type != "ip" {
			continue
		}
		for _, prefix := range list.ipEntries {
			if prefix.Contains(ip) {
				matches = append(matches, id)
				break
			}
		}
	}
	return matches
}

// MatchDomain reports loaded domain sources matching a hostname/URL/email target.
func (m *Manager) MatchDomain(value string) []string {
	host, ok := NormalizeTarget(value)
	if !ok {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var matches []string
	for id, list := range m.loaded {
		if !list.status.Loaded || !m.sources[id].Enabled || m.sources[id].Type != "domain" {
			continue
		}
		for _, entry := range list.domains {
			if (!entry.wildcard && host == entry.name) || (entry.wildcard && strings.HasSuffix(host, "."+entry.name)) {
				matches = append(matches, id)
				break
			}
		}
	}
	return matches
}

// MatchRequest checks the request's Origin/Referer and explicitly supplied sensitive values.
// Callers supply form email addresses and submitted/stored URLs; the request Host is excluded.
func (m *Manager) MatchRequest(r *http.Request, submitted ...string) []string {
	values := append([]string(nil), submitted...)
	if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
		values = append(values, origin)
	} else if referer := r.Header.Get("Referer"); referer != "" {
		values = append(values, referer)
	}
	seen := make(map[string]bool)
	var ids []string
	for _, value := range values {
		for _, id := range m.MatchDomain(value) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// Statuses returns current per-source status, including the fixed 72-hour freshness state.
func (m *Manager) Statuses() map[string]Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]Status, len(m.sources))
	for id, src := range m.sources {
		if !src.Enabled || !m.cfg.Enabled {
			continue
		}
		st := m.loaded[id].status
		st.ID, st.Type = id, src.Type
		if !st.Loaded {
			st.Err = errors.New("blocklist source has never loaded")
		} else {
			st.Stale = st.LastUpdated.IsZero() || m.now().Sub(st.LastUpdated) > MaxAge
		}
		out[id] = st
	}
	return out
}

// Settings returns a copy of the effective runtime settings.
func (m *Manager) Settings() Config {
	cfg := m.cfg
	cfg.ExtraSources = append([]Source(nil), m.cfg.ExtraSources...)
	cfg.TrustedRanges = append([]string(nil), m.cfg.TrustedRanges...)
	return cfg
}

func readUpdated(path string) time.Time {
	b, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	return t
}
