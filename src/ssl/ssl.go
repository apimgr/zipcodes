package ssl

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
	"github.com/go-acme/lego/v5/lego"
	"github.com/go-acme/lego/v5/providers/dns"
	"github.com/go-acme/lego/v5/registration"
)

const (
	defaultMinTLSVersion     = tls.VersionTLS12
	credentialPrefix         = "enc:v1:"
	acmeHTTPPath             = "/.well-known/acme-challenge/"
	letsEncryptRenewalWindow = 30 * 24 * time.Hour
)

var (
	providerEnvironmentMu  sync.Mutex
	rfc2136UnsignedWarning sync.Once
	providerVariable       = regexp.MustCompile(`[A-Z][A-Z0-9_]{2,}`)
)

// Config holds listener and certificate-management settings. CertPath is the
// `{config_dir}/ssl` directory; Cert and Key are optional explicit overrides.
type Config struct {
	Enabled     bool
	ProjectName string
	Cert        string
	Key         string
	CertPath    string
	MinVersion  string
	LetsEncrypt LetsEncryptConfig
}

// LetsEncryptConfig configures ACME issuance and DNS provider credentials.
type LetsEncryptConfig struct {
	Enabled        bool
	Email          string
	Challenge      string
	Staging        bool
	DNSProvider    string
	DNSCredentials map[string]string
	EncryptionKey  []byte
	PersistCreds   func(map[string]string) error
	OnDNSValidated func(time.Time) error
	OnDNSChanged   func()
	OnCertificate  func(CertificateEvent)
}

// CertificateEvent contains non-secret certificate lifecycle information.
type CertificateEvent struct {
	Type       string
	Domain     string
	Subject    string
	NotAfter   time.Time
	OccurredAt time.Time
}

// Manager owns app-managed ACME certificates and listener-backed challenges.
type Manager struct {
	mu             sync.RWMutex
	config         Config
	domains        []string
	certificate    *tls.Certificate
	certificateAt  string
	httpChallenges map[string]httpChallengeValue
	tlsChallenges  map[string]*tls.Certificate
	issueMu        sync.Mutex
}

type httpChallengeValue struct {
	domain string
	auth   string
}

type accountUser struct {
	email        string
	registration *acmeAccount
	privateKey   cryptoSigner
}

func (u *accountUser) GetEmail() string { return u.email }

func (u *accountUser) GetRegistration() *acmeAccount { return u.registration }

func (u *accountUser) GetPrivateKey() cryptoSigner { return u.privateKey }

// NewManager creates an SSL manager with listener-backed ACME challenge stores.
func NewManager(cfg Config) *Manager {
	return &Manager{
		config:         cfg,
		httpChallenges: make(map[string]httpChallengeValue),
		tlsChallenges:  make(map[string]*tls.Certificate),
	}
}

// UpdateConfig atomically changes settings used by later handshakes and renewals.
func (m *Manager) UpdateConfig(cfg Config) {
	m.mu.Lock()
	oldConfig := m.config
	old := oldConfig.LetsEncrypt
	changed := old.DNSProvider != cfg.LetsEncrypt.DNSProvider || !sameCredentials(old.DNSCredentials, cfg.LetsEncrypt.DNSCredentials)
	m.config = cfg
	if certificateConfigChanged(oldConfig, cfg) {
		m.certificate = nil
		m.certificateAt = ""
	}
	callback := cfg.LetsEncrypt.OnDNSChanged
	m.mu.Unlock()
	if changed && callback != nil {
		callback()
	}
}

func certificateConfigChanged(left, right Config) bool {
	return left.Enabled != right.Enabled || left.ProjectName != right.ProjectName || left.Cert != right.Cert || left.Key != right.Key || left.CertPath != right.CertPath || left.MinVersion != right.MinVersion ||
		left.LetsEncrypt.Enabled != right.LetsEncrypt.Enabled || left.LetsEncrypt.Email != right.LetsEncrypt.Email || left.LetsEncrypt.Challenge != right.LetsEncrypt.Challenge ||
		left.LetsEncrypt.Staging != right.LetsEncrypt.Staging || left.LetsEncrypt.DNSProvider != right.LetsEncrypt.DNSProvider ||
		!sameCredentials(left.LetsEncrypt.DNSCredentials, right.LetsEncrypt.DNSCredentials) || subtle.ConstantTimeCompare(left.LetsEncrypt.EncryptionKey, right.LetsEncrypt.EncryptionKey) != 1
}

// ReloadCertificates reloads the selected on-disk certificate after file changes.
func (m *Manager) ReloadCertificates(domains []string) error {
	cert, path, err := m.findCertificate(domains)
	if err != nil {
		m.mu.RLock()
		canIssue := m.config.Enabled && m.config.LetsEncrypt.Enabled
		m.mu.RUnlock()
		if canIssue {
			return nil
		}
		return err
	}
	m.mu.Lock()
	m.certificate = cert
	m.certificateAt = path
	m.domains = cleanDomains(domains)
	m.mu.Unlock()
	return nil
}

// GetTLSConfig returns a TLS config that selects ACME challenge certificates
// only for the ACME ALPN protocol and the managed certificate for normal traffic.
func (m *Manager) GetTLSConfig(domains []string) (*tls.Config, error) {
	domains = cleanDomains(domains)
	m.mu.Lock()
	m.domains = domains
	cfg := m.config
	m.mu.Unlock()

	if !cfg.Enabled {
		return nil, nil
	}
	if len(domains) == 0 {
		return nil, errors.New("TLS is enabled without a configured hostname")
	}
	if err := validateChallenge(cfg.LetsEncrypt.Challenge); err != nil && cfg.LetsEncrypt.Enabled {
		return nil, err
	}
	if cert, path, err := m.findCertificate(domains); err != nil {
		if !cfg.LetsEncrypt.Enabled {
			return nil, err
		}
		log.Printf("WARNING TLS certificate unavailable; ACME issuance will be attempted on the first handshake: %v", err)
	} else {
		m.mu.Lock()
		m.certificate = cert
		m.certificateAt = path
		m.mu.Unlock()
	}

	minimum, err := parseMinTLSVersion(cfg.MinVersion)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: minimum,
		NextProtos: []string{"h2", "http/1.1", tlsalpn01.ACMETLS1Protocol},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello == nil {
				return nil, errors.New("TLS ClientHello is missing")
			}
			if supportsALPN(hello, tlsalpn01.ACMETLS1Protocol) {
				if cert := m.challengeCertificate(hello.ServerName); cert != nil {
					return cert, nil
				}
				return nil, errors.New("no active TLS-ALPN challenge for requested host")
			}
			if cert := m.managedCertificate(hello.ServerName); cert != nil {
				return cert, nil
			}
			if m.hasManagedCertificate() {
				return nil, fmt.Errorf("configured certificate does not cover host %q", hello.ServerName)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := m.ObtainCertificate(ctx, domains); err != nil {
				return nil, err
			}
			if cert := m.managedCertificate(hello.ServerName); cert != nil {
				return cert, nil
			}
			return nil, fmt.Errorf("no certificate is available for %q", hello.ServerName)
		},
	}, nil
}

// GetHTTPHandler serves ACME HTTP-01 tokens on the application's HTTP listener.
func (m *Manager) GetHTTPHandler(fallback http.Handler) http.Handler {
	if fallback == nil {
		fallback = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || !strings.HasPrefix(r.URL.Path, acmeHTTPPath) {
			fallback.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		token := strings.TrimPrefix(r.URL.Path, acmeHTTPPath)
		if token == "" || strings.ContainsAny(token, "/\\") {
			http.NotFound(w, r)
			return
		}
		host := normalizeRequestHost(r.Host)
		m.mu.RLock()
		value, ok := m.httpChallenges[httpChallengeMapKey(host, token)]
		m.mu.RUnlock()
		if !ok || host == "" || !strings.EqualFold(host, value.domain) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write([]byte(value.auth))
	})
}

// ValidateDNSProvider constructs the configured DNS challenge provider without
// creating or modifying any DNS record.
func (m *Manager) ValidateDNSProvider() error {
	m.mu.RLock()
	challengeType := ParseChallenge(m.config.LetsEncrypt.Challenge)
	m.mu.RUnlock()
	if challengeType != "dns-01" {
		return nil
	}
	_, err := m.newDNSProvider()
	return err
}

// ObtainCertificate requests and persists an ACME certificate for all domains.
func (m *Manager) ObtainCertificate(ctx context.Context, domains []string) error {
	m.issueMu.Lock()
	defer m.issueMu.Unlock()

	m.mu.RLock()
	cfg := m.config
	m.mu.RUnlock()
	if !cfg.Enabled || !cfg.LetsEncrypt.Enabled {
		return errors.New("let's encrypt is not enabled")
	}
	if err := validateChallenge(cfg.LetsEncrypt.Challenge); err != nil {
		return err
	}
	domains = cleanDomains(domains)
	if len(domains) == 0 {
		return errors.New("no certificate domains were configured")
	}
	for _, domain := range domains {
		if err := isValidSSLHost(domain, cfg.ProjectName); err != nil {
			return fmt.Errorf("invalid Let's Encrypt domain %q: %w", domain, err)
		}
		if strings.HasPrefix(domain, "*.") && ParseChallenge(cfg.LetsEncrypt.Challenge) != "dns-01" {
			return errors.New("wildcard certificates require the DNS-01 challenge")
		}
	}
	if err := requirePublicResolution(ctx, domains); err != nil {
		return err
	}
	client, user, accountDir, err := m.newACMEClient(ctx, cfg)
	if err != nil {
		return err
	}
	if user.registration == nil {
		registered, registerErr := client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
		if registerErr != nil {
			return fmt.Errorf("register ACME account: %w", registerErr)
		}
		user.registration = registered
		if err := writePrivateJSON(filepath.Join(accountDir, "registration.json"), registered); err != nil {
			return fmt.Errorf("save ACME registration: %w", err)
		}
	}

	request := certificate.ObtainRequest{Domains: domains, Bundle: true, KeyType: certcrypto.EC256}
	resource, err := client.Certificate.Obtain(ctx, request)
	if err != nil {
		return errors.New("obtain Let's Encrypt certificate failed; check the ACME challenge configuration and DNS provider variable names")
	}
	if err := m.saveManagedCertificate(resource, domains); err != nil {
		return err
	}
	return m.markDNSValidated(cfg.LetsEncrypt)
}

// RenewIfNeeded renews only an app-managed certificate whose expiry is within
// the fixed 30-day window. System and user-managed certificates are never
// renewed by this method.
func (m *Manager) RenewIfNeeded(ctx context.Context, domains []string, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now()
	}
	m.mu.RLock()
	cfg := m.config
	path := m.certificateAt
	cert := m.certificate
	m.mu.RUnlock()
	if !cfg.Enabled || !cfg.LetsEncrypt.Enabled {
		return false, nil
	}
	managedPrefix := filepath.Clean(filepath.Join(cfg.CertPath, "letsencrypt")) + string(os.PathSeparator)
	if path == "" || !strings.HasPrefix(filepath.Clean(path)+string(os.PathSeparator), managedPrefix) {
		return false, nil
	}
	if cert == nil {
		loaded, _, err := m.findCertificate(domains)
		if err != nil {
			return false, err
		}
		cert = loaded
	}
	leaf, err := certificateLeaf(cert)
	if err != nil {
		return false, err
	}
	if !certificateRenewalDue(leaf.NotAfter, now) {
		return false, nil
	}
	if err := m.renewManaged(ctx, domains); err != nil {
		m.emit(CertificateEvent{Type: "config.ssl_renewal_failed", Domain: firstDomain(domains), NotAfter: leaf.NotAfter, OccurredAt: now.UTC()})
		return false, err
	}
	if err := m.markDNSValidated(cfg.LetsEncrypt); err != nil {
		return false, err
	}
	return true, nil
}

func certificateRenewalDue(notAfter, now time.Time) bool {
	return !notAfter.After(now.Add(letsEncryptRenewalWindow))
}

// Status returns the selected certificate's subject and validity without key data.
func (m *Manager) Status() (CertificateEvent, bool) {
	m.mu.RLock()
	cert := m.certificate
	path := m.certificateAt
	m.mu.RUnlock()
	if cert == nil {
		return CertificateEvent{}, false
	}
	leaf, err := certificateLeaf(cert)
	if err != nil {
		return CertificateEvent{}, false
	}
	return CertificateEvent{Type: "certificate.status", Domain: strings.TrimSuffix(filepath.Base(filepath.Dir(path)), "."), Subject: leaf.Subject.String(), NotAfter: leaf.NotAfter}, true
}

func (m *Manager) newDNSProvider() (challenge.Provider, error) {
	m.mu.RLock()
	cfg := m.config.LetsEncrypt
	sslDir := m.config.CertPath
	m.mu.RUnlock()
	if strings.TrimSpace(cfg.DNSProvider) == "" {
		return nil, errors.New("DNS-01 requires server.ssl.letsencrypt.dns_provider")
	}
	credentials, encrypted, err := decodeDNSCredentials(cfg)
	if err != nil {
		return nil, err
	}
	if encrypted != nil && cfg.PersistCreds != nil {
		if err := cfg.PersistCreds(encrypted); err != nil {
			return nil, fmt.Errorf("persist encrypted DNS credentials: %w", err)
		}
	}
	providerName := strings.ToLower(strings.TrimSpace(cfg.DNSProvider))
	if providerName == "dnsupdate" {
		providerName = "rfc2136"
	}
	environment := normalizeProviderEnvironment(providerName, credentials)
	if _, unresolvedKeyFile := environment["DNSUPDATE_TSIG_FILE"]; unresolvedKeyFile {
		return nil, errors.New("DNSUPDATE_TSIG_FILE was not imported during startup")
	}
	environment, err = resolveProviderFileCredentials(providerName, environment, sslDir)
	if err != nil {
		return nil, err
	}
	if providerName == "rfc2136" && environment["DNSUPDATE_TSIG_KEY"] == "" && environment["DNSUPDATE_TSIG_SECRET"] == "" && environment["DNSUPDATE_TSIG_FILE"] == "" && environment["DNSUPDATE_TSIG_GSS_PASSWORD"] == "" && environment["DNSUPDATE_TSIG_GSS_KEYTAB_FILE"] == "" {
		rfc2136UnsignedWarning.Do(func() { log.Print("WARNING rfc2136: unsigned update") })
	}
	providerEnvironmentMu.Lock()
	defer providerEnvironmentMu.Unlock()
	previous := snapshotEnvironment()
	os.Clearenv()
	defer restoreEnvironment(previous)
	for key, value := range environment {
		if err := os.Setenv(key, value); err != nil {
			return nil, fmt.Errorf("set DNS provider environment variable %s", key)
		}
	}
	provider, factoryErr := dns.NewDNSChallengeProviderByName(providerName)
	if factoryErr != nil {
		return nil, safeDNSProviderError(providerName, factoryErr, environment)
	}
	return provider, nil
}

func (m *Manager) newACMEClient(ctx context.Context, cfg Config) (*lego.Client, *accountUser, string, error) {
	if cfg.CertPath == "" {
		return nil, nil, "", errors.New("SSL certificate directory is not configured")
	}
	accountDir := filepath.Join(cfg.CertPath, "letsencrypt", "account")
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		return nil, nil, "", fmt.Errorf("create ACME account directory: %w", err)
	}
	if err := os.Chmod(accountDir, 0o700); err != nil {
		return nil, nil, "", fmt.Errorf("secure ACME account directory: %w", err)
	}
	keyPath := filepath.Join(accountDir, "account.key")
	key, err := loadOrCreateAccountKey(keyPath)
	if err != nil {
		return nil, nil, "", err
	}
	registrationPath := filepath.Join(accountDir, "registration.json")
	user := &accountUser{email: cfg.LetsEncrypt.Email, privateKey: key}
	if data, readErr := os.ReadFile(registrationPath); readErr == nil {
		var account acmeAccount
		if jsonErr := json.Unmarshal(data, &account); jsonErr != nil {
			return nil, nil, "", fmt.Errorf("parse ACME registration metadata: %w", jsonErr)
		}
		user.registration = &account
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, nil, "", fmt.Errorf("read ACME registration metadata: %w", readErr)
	}
	clientConfig := lego.NewConfig(user)
	if cfg.LetsEncrypt.Staging {
		clientConfig.CADirURL = lego.DirectoryURLLetsEncryptStaging
	} else {
		clientConfig.CADirURL = lego.DirectoryURLLetsEncrypt
	}
	client, err := lego.NewClient(clientConfig)
	if err != nil {
		return nil, nil, "", fmt.Errorf("configure ACME client: %w", err)
	}
	provider, err := m.challengeProvider(cfg)
	if err != nil {
		return nil, nil, "", err
	}
	switch ParseChallenge(cfg.LetsEncrypt.Challenge) {
	case "http-01":
		err = client.Challenge.SetHTTP01Provider(m)
	case "tls-alpn-01":
		err = client.Challenge.SetTLSALPN01Provider(m)
	case "dns-01":
		err = client.Challenge.SetDNS01Provider(provider)
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("configure %s ACME challenge: %w", ParseChallenge(cfg.LetsEncrypt.Challenge), err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, "", err
	}
	return client, user, accountDir, nil
}

func (m *Manager) challengeProvider(cfg Config) (challenge.Provider, error) {
	if ParseChallenge(cfg.LetsEncrypt.Challenge) == "dns-01" {
		return m.newDNSProvider()
	}
	return m, nil
}

// Present stores a challenge response without opening a listener.
func (m *Manager) Present(ctx context.Context, domain, token, keyAuth string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	challengeType := ParseChallenge(m.config.LetsEncrypt.Challenge)
	m.mu.RUnlock()
	switch challengeType {
	case "http-01":
		if token == "" || strings.ContainsAny(token, "/\\") {
			return errors.New("invalid HTTP-01 token")
		}
		m.mu.Lock()
		domain = strings.ToLower(strings.TrimSuffix(domain, "."))
		m.httpChallenges[httpChallengeMapKey(domain, token)] = httpChallengeValue{domain: domain, auth: keyAuth}
		m.mu.Unlock()
		return nil
	case "tls-alpn-01":
		cert, err := tlsalpn01.ChallengeCert(domain, keyAuth)
		if err != nil {
			return fmt.Errorf("create TLS-ALPN challenge certificate: %w", err)
		}
		m.mu.Lock()
		m.tlsChallenges[strings.ToLower(strings.TrimSuffix(domain, "."))] = cert
		m.mu.Unlock()
		return nil
	default:
		return errors.New("listener challenge provider called while DNS-01 is selected")
	}
}

// CleanUp removes one presented ACME challenge response.
func (m *Manager) CleanUp(ctx context.Context, domain, token, keyAuth string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.httpChallenges, httpChallengeMapKey(strings.ToLower(strings.TrimSuffix(domain, ".")), token))
	delete(m.tlsChallenges, strings.ToLower(strings.TrimSuffix(domain, ".")))
	m.mu.Unlock()
	return nil
}

func (m *Manager) challengeCertificate(serverName string) *tls.Certificate {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tlsChallenges[strings.ToLower(strings.TrimSuffix(serverName, "."))]
}

func (m *Manager) managedCertificate(serverName string) *tls.Certificate {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.certificate == nil {
		return nil
	}
	leaf, err := certificateLeaf(m.certificate)
	if err != nil || serverName == "" {
		return m.certificate
	}
	if !certificateMatchesHostname(leaf, serverName) {
		return nil
	}
	return m.certificate
}

func (m *Manager) hasManagedCertificate() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.certificate != nil
}

// HasCertificate reports whether a usable on-disk certificate is already loaded.
// It does not initiate ACME issuance or make network requests.
func (m *Manager) HasCertificate() bool { return m.hasManagedCertificate() }

func (m *Manager) emit(event CertificateEvent) {
	m.mu.RLock()
	callback := m.config.LetsEncrypt.OnCertificate
	m.mu.RUnlock()
	if callback != nil {
		callback(event)
	}
}

func (m *Manager) markDNSValidated(cfg LetsEncryptConfig) error {
	if ParseChallenge(cfg.Challenge) != "dns-01" || cfg.OnDNSValidated == nil {
		return nil
	}
	if err := cfg.OnDNSValidated(time.Now().UTC()); err != nil {
		return fmt.Errorf("record DNS credential validation time: %w", err)
	}
	return nil
}

func parseMinTLSVersion(value string) (uint16, error) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "", "TLS1.2", "TLS_1_2", "1.2":
		return defaultMinTLSVersion, nil
	case "TLS1.3", "TLS_1_3", "1.3":
		return tls.VersionTLS13, nil
	default:
		return 0, fmt.Errorf("invalid TLS minimum version %q", value)
	}
}

func supportsALPN(hello *tls.ClientHelloInfo, protocol string) bool {
	for _, supported := range hello.SupportedProtos {
		if supported == protocol {
			return true
		}
	}
	return false
}

func cleanDomains(domains []string) []string {
	result := make([]string, 0, len(domains))
	seen := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		domain = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(domain, ".")))
		if domain == "" {
			continue
		}
		if _, found := seen[domain]; found {
			continue
		}
		seen[domain] = struct{}{}
		result = append(result, domain)
	}
	return result
}

func normalizeRequestHost(host string) string {
	host = strings.TrimSpace(host)
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

func httpChallengeMapKey(domain, token string) string {
	return strings.ToLower(strings.TrimSuffix(domain, ".")) + "\x00" + token
}

// ParseChallenge normalizes an ACME challenge type and defaults to HTTP-01.
func ParseChallenge(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "tls-alpn-01", "tlsalpn01", "tls-alpn", "tls":
		return "tls-alpn-01"
	case "dns-01", "dns01", "dns":
		return "dns-01"
	default:
		return "http-01"
	}
}

func validateChallenge(value string) error {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "http-01", "http01", "http", "tls-alpn-01", "tlsalpn01", "tls-alpn", "tls", "dns-01", "dns01", "dns":
		return nil
	default:
		return fmt.Errorf("unsupported Let's Encrypt challenge type %q", value)
	}
}

// ChallengeServer remains available for callers that need a standalone token
// store; production ACME challenges use Manager so no challenge socket is opened.
type ChallengeServer struct {
	tokens map[string]string
	mu     sync.RWMutex
}

// NewChallengeServer creates a token-only HTTP challenge handler.
func NewChallengeServer() *ChallengeServer {
	return &ChallengeServer{tokens: make(map[string]string)}
}

// SetToken adds a challenge response.
func (cs *ChallengeServer) SetToken(token, auth string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.tokens[token] = auth
}

// ClearToken removes a challenge response.
func (cs *ChallengeServer) ClearToken(token string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	delete(cs.tokens, token)
}

// ServeHTTP reports whether the request was an ACME token path.
func (cs *ChallengeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, acmeHTTPPath) {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return true
	}
	token := strings.TrimPrefix(r.URL.Path, acmeHTTPPath)
	cs.mu.RLock()
	auth, ok := cs.tokens[token]
	cs.mu.RUnlock()
	if !ok || token == "" || strings.ContainsAny(token, "/\\") {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(auth))
	}
	return true
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

var _ challenge.Provider = (*Manager)(nil)
