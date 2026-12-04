package overlay

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base32"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/sha3"
)

const torKeyHeaderSize = 32

var torBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

var (
	ErrVanityCandidateNotFound  = errors.New("tor vanity candidate not found")
	ErrVanityCandidateAmbiguous = errors.New("tor vanity candidate is ambiguous")
)

// VanityConflictError identifies the prefix of an already-running search.
type VanityConflictError struct{ Prefix string }

func (e *VanityConflictError) Error() string {
	return fmt.Sprintf("vanity search already running for prefix %q", e.Prefix)
}

// VanityProgress is safe to return to an operator-facing status endpoint.
// It contains public addresses and work counters only, never key material.
type VanityProgress struct {
	State          string   `json:"state"`
	Prefix         string   `json:"prefix,omitempty"`
	Workers        int      `json:"workers,omitempty"`
	Attempts       uint64   `json:"attempts,omitempty"`
	Rate           float64  `json:"rate,omitempty"`
	ElapsedSeconds float64  `json:"elapsed_seconds,omitempty"`
	Candidates     []string `json:"candidates,omitempty"`
}

// VanityManager runs one bounded-prefix search and stores found candidates in
// Tor's native hidden-service key format beneath its private candidate root.
type VanityManager struct {
	root string

	mu       sync.Mutex
	cancel   func()
	done     chan struct{}
	state    string
	prefix   string
	workers  int
	started  time.Time
	attempts atomic.Uint64
}

func NewVanityManager(dataDir string) (*VanityManager, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("tor data directory is required")
	}
	root := filepath.Join(dataDir, "tor", "vanity")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create Tor vanity directory: %w", err)
	}
	if err := enforceTorPrivate(root, 0o700); err != nil {
		return nil, fmt.Errorf("secure Tor vanity directory: %w", err)
	}
	return &VanityManager{root: root, state: "idle"}, nil
}

func DefaultVanityWorkers() int {
	workers := runtime.NumCPU() - 1
	if workers < 1 {
		return 1
	}
	return workers
}

func ValidateVanitySearch(prefix string, workers int) (int, error) {
	if len(prefix) < 1 || len(prefix) > 6 {
		return 0, errors.New("vanity prefix must contain 1 to 6 lowercase base32 characters")
	}
	for _, char := range prefix {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", char) {
			return 0, errors.New("vanity prefix must contain only lowercase base32 characters a-z and 2-7")
		}
	}
	if workers == 0 {
		workers = DefaultVanityWorkers()
	}
	if workers < 1 || workers > runtime.NumCPU() {
		return 0, fmt.Errorf("vanity workers must be between 1 and %d", runtime.NumCPU())
	}
	return workers, nil
}

func (m *VanityManager) Start(prefix string, workers int) error {
	workers, err := ValidateVanitySearch(prefix, workers)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == "running" {
		return &VanityConflictError{Prefix: m.prefix}
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.done = make(chan struct{})
	m.state, m.prefix, m.workers, m.started = "running", prefix, workers, time.Now()
	m.attempts.Store(0)
	done := m.done
	go m.search(ctx, cancel, done, prefix, workers)
	return nil
}

func (m *VanityManager) search(ctx context.Context, cancel context.CancelFunc, done chan struct{}, prefix string, workers int) {
	defer close(done)
	var workerGroup sync.WaitGroup
	found := make(chan string, 1)
	for index := 0; index < workers; index++ {
		workerGroup.Add(1)
		go func() {
			defer workerGroup.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
				}
				publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					return
				}
				address := TorOnionAddress(publicKey)
				m.attempts.Add(1)
				if strings.HasPrefix(address, prefix) {
					if err := m.writeCandidate(address, publicKey, torExpandedSecret(privateKey.Seed())); err == nil {
						select {
						case found <- address:
							cancel()
						default:
						}
					}
					return
				}
			}
		}()
	}
	workerGroup.Wait()
	foundCandidate := false
	select {
	case <-found:
		foundCandidate = true
	default:
	}
	m.mu.Lock()
	if foundCandidate {
		m.state = "found"
	} else if m.state == "running" {
		m.state = "idle"
	}
	m.cancel = nil
	m.mu.Unlock()
}

func TorOnionAddress(publicKey ed25519.PublicKey) string {
	if len(publicKey) != ed25519.PublicKeySize {
		return ""
	}
	versioned := make([]byte, 0, ed25519.PublicKeySize+3)
	versioned = append(versioned, publicKey...)
	checksumInput := append([]byte(".onion checksum"), publicKey...)
	checksumInput = append(checksumInput, 3)
	//nolint:govet // Keep the fixed-size checksum result for the versioned address payload.
	checksum := sha3.Sum256(checksumInput)
	versioned = append(versioned, checksum[:2]...)
	versioned = append(versioned, 3)
	return strings.ToLower(torBase32.EncodeToString(versioned)) + ".onion"
}

func (m *VanityManager) writeCandidate(address string, publicKey ed25519.PublicKey, expandedSecret []byte) error {
	if !validTorAddress(address) || len(publicKey) != ed25519.PublicKeySize || !validTorExpandedSecret(expandedSecret) {
		return errors.New("invalid Tor vanity key candidate")
	}
	files := map[string][]byte{
		"hs_ed25519_secret_key": torKeyFile("secret", expandedSecret),
		"hs_ed25519_public_key": torKeyFile("public", publicKey),
		"hostname":              []byte(address + "\n"),
	}
	return m.writeCandidateFiles(address, files)
}

func (m *VanityManager) writeCandidateFiles(address string, files map[string][]byte) error {
	if !validTorAddress(address) {
		return errors.New("invalid Tor vanity candidate address")
	}
	if err := os.MkdirAll(m.root, 0o700); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(m.root, ".candidate-")
	if err != nil {
		return fmt.Errorf("create Tor vanity candidate: %w", err)
	}
	defer func() { _ = os.RemoveAll(temporary) }()
	if err := enforceTorPrivate(temporary, 0o700); err != nil {
		return err
	}
	for name, contents := range files {
		if err := writePrivateTorFile(filepath.Join(temporary, name), contents); err != nil {
			return fmt.Errorf("write Tor vanity candidate file: %w", err)
		}
	}
	target := filepath.Join(m.root, address)
	if err := os.Rename(temporary, target); err != nil {
		return fmt.Errorf("publish Tor vanity candidate: %w", err)
	}
	return enforceTorPrivate(target, 0o700)
}

func validTorAddress(address string) bool {
	if len(address) != 62 || !strings.HasSuffix(address, ".onion") {
		return false
	}
	for _, char := range strings.TrimSuffix(address, ".onion") {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", char) {
			return false
		}
	}
	return true
}

// Candidates returns the addresses of complete, well-formed stored key sets.
func (m *VanityManager) Candidates() []string {
	paths, _ := filepath.Glob(filepath.Join(m.root, "*.onion"))
	addresses := make([]string, 0, len(paths))
	for _, path := range paths {
		address := filepath.Base(path)
		if _, _, err := readCandidateFiles(path, address); err == nil {
			addresses = append(addresses, address)
		}
	}
	sort.Strings(addresses)
	return addresses
}

// ResolveCandidate accepts a unique address prefix or, when omitted, a sole candidate.
func (m *VanityManager) ResolveCandidate(prefix string) (string, error) {
	if prefix != "" && !validTorCandidatePrefix(prefix) {
		return "", ErrVanityCandidateNotFound
	}
	var matches []string
	for _, address := range m.Candidates() {
		if prefix == "" || strings.HasPrefix(address, prefix) {
			matches = append(matches, address)
		}
	}
	if len(matches) == 0 {
		return "", ErrVanityCandidateNotFound
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("%w: %s", ErrVanityCandidateAmbiguous, strings.Join(matches, ", "))
	}
	return matches[0], nil
}

func validTorCandidatePrefix(prefix string) bool {
	if strings.HasSuffix(prefix, ".onion") {
		return validTorAddress(prefix)
	}
	if len(prefix) > 56 {
		return false
	}
	for _, char := range prefix {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", char) {
			return false
		}
	}
	return true
}

// Import copies a compatible Tor hidden-service key directory into the private candidate store.
func (m *VanityManager) Import(source string) (string, error) {
	if !filepath.IsAbs(source) {
		return "", errors.New("tor key import path must be absolute")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return "", fmt.Errorf("inspect Tor key directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("tor key import path must be a real directory")
	}
	files, address, err := readCandidateFiles(source, "")
	if err != nil {
		return "", err
	}
	if err := m.writeCandidateFiles(address, files); err != nil {
		return "", err
	}
	return address, nil
}

func readCandidateFiles(directory, expectedAddress string) (map[string][]byte, string, error) {
	read := func(name string, size int) ([]byte, error) {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("read Tor key file %s: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() != int64(size) {
			return nil, fmt.Errorf("tor key file %s is not a regular file of the expected size", name)
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read Tor key file %s: %w", name, err)
		}
		return contents, nil
	}
	secret, err := read("hs_ed25519_secret_key", torKeyHeaderSize+ed25519.PrivateKeySize)
	if err != nil {
		return nil, "", err
	}
	public, err := read("hs_ed25519_public_key", torKeyHeaderSize+ed25519.PublicKeySize)
	if err != nil {
		return nil, "", err
	}
	hostname, err := read("hostname", 62+1)
	if err != nil {
		return nil, "", err
	}
	if !validKeyFileHeader(secret, "secret") || !validKeyFileHeader(public, "public") {
		return nil, "", errors.New("tor key files have invalid headers")
	}
	if !validTorExpandedSecret(secret[torKeyHeaderSize:]) {
		return nil, "", errors.New("tor secret key is not a valid expanded Ed25519 key")
	}
	publicKey := ed25519.PublicKey(public[torKeyHeaderSize:])
	address := TorOnionAddress(publicKey)
	if !validTorAddress(address) || string(hostname) != address+"\n" || (expectedAddress != "" && expectedAddress != address) {
		return nil, "", errors.New("tor key hostname does not match its public key")
	}
	return map[string][]byte{
		"hs_ed25519_secret_key": secret,
		"hs_ed25519_public_key": public,
		"hostname":              hostname,
	}, address, nil
}

func validKeyFileHeader(contents []byte, kind string) bool {
	if len(contents) < torKeyHeaderSize {
		return false
	}
	header := []byte("== ed25519v1-" + kind + ": type0 ==")
	if !strings.HasPrefix(string(contents[:torKeyHeaderSize]), string(header)) {
		return false
	}
	for _, value := range contents[len(header):torKeyHeaderSize] {
		if value != 0 {
			return false
		}
	}
	return true
}

// VanityKeySwap records a key-directory replacement so a caller can commit or roll it back.
type VanityKeySwap struct {
	site      string
	previous  string
	candidate string
	finished  bool
}

// BeginApply atomically replaces the live Tor key directory with a stored candidate.
func (m *VanityManager) BeginApply(siteDirectory, prefix string) (*VanityKeySwap, string, error) {
	address, err := m.ResolveCandidate(prefix)
	if err != nil {
		return nil, "", err
	}
	candidate := filepath.Join(m.root, address)
	if _, _, err := readCandidateFiles(candidate, address); err != nil {
		return nil, "", err
	}
	if filepath.Clean(filepath.Dir(siteDirectory)) != filepath.Clean(filepath.Dir(m.root)) {
		return nil, "", errors.New("active tor site and vanity candidate must share the tor data directory")
	}
	siteInfo, err := os.Lstat(siteDirectory)
	if err != nil {
		return nil, "", fmt.Errorf("inspect active Tor site directory: %w", err)
	}
	if !siteInfo.IsDir() || siteInfo.Mode()&os.ModeSymlink != 0 {
		return nil, "", errors.New("active tor site path is not a real directory")
	}
	previous := siteDirectory + ".previous"
	if _, err := os.Lstat(previous); err == nil {
		return nil, "", errors.New("previous tor site backup already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("inspect previous Tor site backup: %w", err)
	}
	if err := os.Rename(siteDirectory, previous); err != nil {
		return nil, "", fmt.Errorf("preserve current Tor site keys: %w", err)
	}
	if err := os.Rename(candidate, siteDirectory); err != nil {
		if rollbackErr := os.Rename(previous, siteDirectory); rollbackErr != nil {
			return nil, "", errors.Join(fmt.Errorf("install Tor vanity candidate: %w", err), fmt.Errorf("restore previous Tor site: %w", rollbackErr))
		}
		return nil, "", fmt.Errorf("install Tor vanity candidate: %w", err)
	}
	swap := &VanityKeySwap{site: siteDirectory, previous: previous, candidate: candidate}
	if err := enforceTorPrivate(siteDirectory, 0o700); err != nil {
		if rollbackErr := swap.Rollback(); rollbackErr != nil {
			return nil, "", errors.Join(fmt.Errorf("secure applied Tor site: %w", err), rollbackErr)
		}
		return nil, "", fmt.Errorf("secure applied Tor site: %w", err)
	}
	return swap, address, nil
}

// Commit removes the preserved old key directory after the new Tor identity is verified.
func (s *VanityKeySwap) Commit() error {
	if s == nil || s.finished {
		return errors.New("tor key swap is already finished")
	}
	if err := os.RemoveAll(s.previous); err != nil {
		return fmt.Errorf("remove previous Tor site keys: %w", err)
	}
	s.finished = true
	return nil
}

// Rollback restores the previous Tor identity after a failed restart or hostname check.
func (s *VanityKeySwap) Rollback() error {
	if s == nil || s.finished {
		return errors.New("tor key swap is already finished")
	}
	if err := os.Rename(s.site, s.candidate); err != nil {
		return fmt.Errorf("preserve failed Tor candidate: %w", err)
	}
	if err := os.Rename(s.previous, s.site); err != nil {
		if restoreErr := os.Rename(s.candidate, s.site); restoreErr != nil {
			return errors.Join(fmt.Errorf("restore previous Tor site: %w", err), fmt.Errorf("restore failed candidate to live site: %w", restoreErr))
		}
		return fmt.Errorf("restore previous Tor site: %w", err)
	}
	s.finished = true
	return nil
}

func torExpandedSecret(seed []byte) []byte {
	if len(seed) != ed25519.SeedSize {
		return nil
	}
	hashed := sha512.Sum512(seed)
	expanded := make([]byte, ed25519.PrivateKeySize)
	copy(expanded[:32], hashed[:32])
	expanded[0] &= 248
	expanded[31] &= 63
	expanded[31] |= 64
	copy(expanded[32:], hashed[32:])
	return expanded
}

func validTorExpandedSecret(secret []byte) bool {
	return len(secret) == ed25519.PrivateKeySize && secret[0]&7 == 0 && secret[31]&0x80 == 0 && secret[31]&0x40 != 0
}

func torKeyFile(kind string, key []byte) []byte {
	header := []byte("== ed25519v1-" + kind + ": type0 ==")
	file := make([]byte, torKeyHeaderSize+len(key))
	copy(file, header)
	copy(file[torKeyHeaderSize:], key)
	return file
}

func (m *VanityManager) Stop() bool {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	<-done
	return true
}

func (m *VanityManager) Status() VanityProgress {
	m.mu.Lock()
	state, prefix, workers, started := m.state, m.prefix, m.workers, m.started
	attempts := m.attempts.Load()
	m.mu.Unlock()
	addresses := m.Candidates()
	progress := VanityProgress{State: state, Prefix: prefix, Workers: workers, Attempts: attempts, Candidates: addresses}
	if state == "idle" && len(addresses) > 0 {
		progress.State = "found"
	}
	if !started.IsZero() {
		elapsed := time.Since(started).Seconds()
		progress.ElapsedSeconds = elapsed
		if elapsed > 0 {
			progress.Rate = float64(attempts) / elapsed
		}
	}
	if state == "idle" && len(addresses) == 0 {
		progress = VanityProgress{State: "idle"}
	}
	return progress
}
