package ssl

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/registration"
	"golang.org/x/net/publicsuffix"
)

type savedCertificate struct {
	ID             string             `json:"id"`
	Domains        []string           `json:"domains"`
	KeyType        certcrypto.KeyType `json:"keyType"`
	PreferredChain string             `json:"preferredChain,omitempty"`
	Profile        string             `json:"profile,omitempty"`
	CertURL        string             `json:"certUrl"`
	CertStableURL  string             `json:"certStableUrl"`
}

func (m *Manager) findCertificate(domains []string) (*tls.Certificate, string, error) {
	m.mu.RLock()
	cfg := m.config
	m.mu.RUnlock()

	if (cfg.Cert == "") != (cfg.Key == "") {
		return nil, "", fmt.Errorf("server.ssl.cert and server.ssl.key must be set together (configured paths: cert=%q key=%q)", cfg.Cert, cfg.Key)
	}
	candidates := certificateCandidates(cfg, domains)
	var lastErr error
	for _, candidate := range candidates {
		cert, path, err := loadAndValidateCertificate(candidate[0], candidate[1], domains)
		if err == nil {
			return cert, path, nil
		}
		lastErr = err
	}
	checkedPaths := make([]string, 0, len(candidates)*2)
	for _, candidate := range candidates {
		checkedPaths = append(checkedPaths, candidate[0], candidate[1])
	}
	if lastErr != nil {
		return nil, "", fmt.Errorf("no valid certificate was found in the configured lookup order (checked %s): %w", strings.Join(checkedPaths, ", "), lastErr)
	}
	return nil, "", fmt.Errorf("no valid certificate was found in the configured lookup order (checked %s)", strings.Join(checkedPaths, ", "))
}

func certificateCandidates(cfg Config, domains []string) [][2]string {
	if cfg.Cert != "" || cfg.Key != "" {
		return [][2]string{{cfg.Cert, cfg.Key}}
	}

	candidates := [][2]string{{
		filepath.Join("/etc/letsencrypt/live/domain", "fullchain.pem"),
		filepath.Join("/etc/letsencrypt/live/domain", "privkey.pem"),
	}}
	cleanedDomains := cleanDomains(domains)
	for _, domain := range cleanedDomains {
		directory := filepath.Join("/etc/letsencrypt/live", storageDomain(domain))
		candidates = append(candidates, [2]string{
			filepath.Join(directory, "fullchain.pem"),
			filepath.Join(directory, "privkey.pem"),
		})
	}
	if cfg.CertPath != "" {
		for _, domain := range cleanedDomains {
			directory := filepath.Join(cfg.CertPath, "letsencrypt", storageDomain(domain))
			candidates = append(candidates, [2]string{
				filepath.Join(directory, "fullchain.pem"),
				filepath.Join(directory, "privkey.pem"),
			})
		}
		for _, domain := range cleanedDomains {
			directory := filepath.Join(cfg.CertPath, "local", storageDomain(domain))
			certPath := filepath.Join(directory, "cert.pem")
			keyPath := filepath.Join(directory, "key.pem")
			if !fileExists(certPath) || !fileExists(keyPath) {
				certPath = filepath.Join(directory, "fullchain.pem")
				keyPath = filepath.Join(directory, "privkey.pem")
			}
			candidates = append(candidates, [2]string{certPath, keyPath})
		}
	}
	return candidates
}

func loadAndValidateCertificate(certPath, keyPath string, domains []string) (*tls.Certificate, string, error) {
	if !fileExists(certPath) || !fileExists(keyPath) {
		return nil, "", fmt.Errorf("certificate or key file is missing: %s", certPath)
	}
	loaded, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, "", fmt.Errorf("load TLS certificate %s: %w", certPath, err)
	}
	if err := validateCertificate(&loaded, domains, time.Now()); err != nil {
		return nil, "", fmt.Errorf("validate TLS certificate %s: %w", certPath, err)
	}
	return &loaded, certPath, nil
}

func validateCertificate(cert *tls.Certificate, domains []string, now time.Time) error {
	leaf, err := certificateLeaf(cert)
	if err != nil {
		return err
	}
	if now.Before(leaf.NotBefore) {
		return errors.New("certificate is not valid yet")
	}
	if !now.Before(leaf.NotAfter) {
		return errors.New("certificate has expired")
	}
	for _, domain := range cleanDomains(domains) {
		verifyDomain := domain
		if strings.HasPrefix(domain, "*.") {
			verifyDomain = "ssl-wildcard." + strings.TrimPrefix(domain, "*.")
		}
		if !certificateMatchesHostname(leaf, verifyDomain) {
			return fmt.Errorf("certificate does not match configured FQDN %q", domain)
		}
	}
	return nil
}

func certificateMatchesHostname(leaf *x509.Certificate, hostname string) bool {
	if err := leaf.VerifyHostname(hostname); err == nil {
		return true
	}
	commonName := strings.TrimSuffix(strings.TrimSpace(leaf.Subject.CommonName), ".")
	hostname = strings.TrimSuffix(strings.TrimSpace(hostname), ".")
	if commonName == "" || hostname == "" {
		return false
	}
	if !strings.Contains(commonName, "*") {
		return strings.EqualFold(commonName, hostname)
	}
	if !strings.HasPrefix(commonName, "*.") || strings.Count(commonName, "*") != 1 {
		return false
	}
	suffix := "." + strings.TrimPrefix(commonName, "*.")
	lowerHostname := strings.ToLower(hostname)
	lowerSuffix := strings.ToLower(suffix)
	if !strings.HasSuffix(lowerHostname, lowerSuffix) {
		return false
	}
	label := strings.TrimSuffix(lowerHostname, lowerSuffix)
	return label != "" && !strings.Contains(label, ".")
}

func certificateLeaf(cert *tls.Certificate) (*x509.Certificate, error) {
	if cert == nil || len(cert.Certificate) == 0 {
		return nil, errors.New("TLS certificate is empty")
	}
	if cert.Leaf != nil {
		return cert.Leaf, nil
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse TLS leaf certificate: %w", err)
	}
	cert.Leaf = leaf
	return leaf, nil
}

func (m *Manager) saveManagedCertificate(resource *certificate.Resource, domains []string) error {
	if resource == nil || len(resource.Certificate) == 0 || len(resource.PrivateKey) == 0 {
		return errors.New("ACME returned an incomplete certificate resource")
	}
	loaded, err := tls.X509KeyPair(resource.Certificate, resource.PrivateKey)
	if err != nil {
		return fmt.Errorf("validate issued TLS certificate and key: %w", err)
	}
	if err := validateCertificate(&loaded, domains, time.Now()); err != nil {
		return fmt.Errorf("validate issued TLS certificate: %w", err)
	}
	m.mu.RLock()
	cfg := m.config
	m.mu.RUnlock()
	if cfg.CertPath == "" {
		return errors.New("SSL certificate directory is not configured")
	}
	primary := firstDomain(domains)
	if primary == "" {
		return errors.New("ACME certificate has no primary domain")
	}
	destination := filepath.Join(cfg.CertPath, "letsencrypt", storageDomain(primary))
	if err := replaceCertificateDirectory(destination, resource); err != nil {
		return err
	}
	certPath := filepath.Join(destination, "fullchain.pem")
	m.mu.Lock()
	m.certificate = &loaded
	m.certificateAt = certPath
	m.domains = cleanDomains(domains)
	m.mu.Unlock()
	leaf, _ := certificateLeaf(&loaded)
	m.emit(CertificateEvent{Type: "config.ssl_updated", Domain: primary, Subject: leaf.Subject.String(), NotAfter: leaf.NotAfter, OccurredAt: time.Now().UTC()})
	return nil
}

func replaceCertificateDirectory(destination string, resource *certificate.Resource) error {
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create app-managed TLS directory: %w", err)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		return fmt.Errorf("secure app-managed TLS directory: %w", err)
	}
	if info, err := os.Lstat(destination); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to replace a symlinked app-managed certificate directory")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".certificate-stage-")
	if err != nil {
		return fmt.Errorf("stage certificate update: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := os.Chmod(stage, 0o700); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(stage, "fullchain.pem"), resource.Certificate); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(stage, "privkey.pem"), resource.PrivateKey); err != nil {
		return err
	}
	metadata := savedCertificate{
		ID: resource.ID, Domains: resource.Domains, KeyType: resource.KeyType,
		PreferredChain: resource.PreferredChain, Profile: resource.Profile,
		CertURL: resource.CertURL, CertStableURL: resource.CertStableURL,
	}
	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode certificate metadata: %w", err)
	}
	if err := writePrivateFile(filepath.Join(stage, "resource.json"), append(metadataBytes, '\n')); err != nil {
		return err
	}
	if err := syncDirectory(stage); err != nil {
		return err
	}
	backup := destination + ".previous"
	_ = os.RemoveAll(backup)
	if _, err := os.Lstat(destination); err == nil {
		if err := os.Rename(destination, backup); err != nil {
			return fmt.Errorf("preserve previous certificate: %w", err)
		}
	}
	if err := os.Rename(stage, destination); err != nil {
		if _, backupErr := os.Lstat(backup); backupErr == nil {
			_ = os.Rename(backup, destination)
		}
		return fmt.Errorf("activate certificate update: %w", err)
	}
	_ = os.RemoveAll(backup)
	return syncDirectory(parent)
}

func writePrivateFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create private TLS file %s: %w", filepath.Base(path), err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func (m *Manager) renewManaged(ctx context.Context, domains []string) error {
	m.issueMu.Lock()
	defer m.issueMu.Unlock()
	m.mu.RLock()
	cfg := m.config
	m.mu.RUnlock()
	if !cfg.LetsEncrypt.Enabled {
		return errors.New("let's encrypt is not enabled")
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
			return err
		}
	}
	path := filepath.Join(cfg.CertPath, "letsencrypt", storageDomain(firstDomain(domains)))
	resourcePath := filepath.Join(path, "resource.json")
	metadata, err := os.ReadFile(resourcePath)
	if err != nil {
		return fmt.Errorf("read ACME certificate metadata: %w", err)
	}
	var saved savedCertificate
	if err := json.Unmarshal(metadata, &saved); err != nil {
		return fmt.Errorf("parse ACME certificate metadata: %w", err)
	}
	certificatePEM, err := os.ReadFile(filepath.Join(path, "fullchain.pem"))
	if err != nil {
		return fmt.Errorf("read current ACME certificate: %w", err)
	}
	privateKeyPEM, err := os.ReadFile(filepath.Join(path, "privkey.pem"))
	if err != nil {
		return fmt.Errorf("read current ACME private key: %w", err)
	}
	resource := certificate.Resource{
		ID: saved.ID, Domains: saved.Domains, KeyType: saved.KeyType,
		PreferredChain: saved.PreferredChain, Profile: saved.Profile,
		CertURL: saved.CertURL, CertStableURL: saved.CertStableURL,
		Certificate: certificatePEM, PrivateKey: privateKeyPEM,
	}
	result, err := client.Certificate.Renew(ctx, resource, &certificate.RenewOptions{Bundle: true, KeyType: certcrypto.EC256})
	if err != nil {
		return errors.New("renew Let's Encrypt certificate failed; check the ACME challenge configuration and DNS provider variable names")
	}
	return m.saveManagedCertificate(result, domains)
}

// IsValidSSLHost rejects internal names and hosts that cannot receive a public
// CA certificate. Wildcards are allowed only as a left-most label.
func IsValidSSLHost(host string) error {
	return isValidSSLHost(host, "")
}

func isValidSSLHost(host, projectName string) error {
	host = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if strings.HasPrefix(host, "*.") {
		host = strings.TrimPrefix(host, "*.")
	} else if strings.Contains(host, "*") {
		return errors.New("wildcard is permitted only as the left-most label")
	}
	if host == "" || net.ParseIP(host) != nil {
		return errors.New("public DNS hostname is required")
	}
	if strings.ContainsAny(host, "/\\:@") {
		return errors.New("hostname contains invalid characters")
	}
	if isDevelopmentHostname(host, projectName) {
		return errors.New("development and overlay hostnames cannot receive a public CA certificate")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || !dnsLabelPattern.MatchString(label) {
			return errors.New("hostname contains an invalid DNS label")
		}
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil {
		return errors.New("hostname must contain a registrable public suffix")
	}
	return nil
}

var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

var developmentSuffixes = []string{
	"local", "test", "example", "invalid", "localhost", "lan", "internal", "home",
	"localdomain", "home.arpa", "intranet", "corp", "private", "onion", "i2p",
}

func isDevelopmentHostname(host, projectName string) bool {
	for _, suffix := range developmentSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	projectName = strings.ToLower(strings.Trim(strings.TrimSpace(projectName), "."))
	return projectName != "" && (host == projectName || strings.HasSuffix(host, "."+projectName))
}

func requirePublicResolution(ctx context.Context, domains []string) error {
	for _, domain := range domains {
		lookupName := strings.TrimPrefix(domain, "*.")
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, lookupName)
		if err != nil {
			return fmt.Errorf("domain %q is not publicly resolvable", domain)
		}
		public := false
		for _, address := range addresses {
			parsed, ok := netip.AddrFromSlice(address.IP)
			if ok && parsed.IsGlobalUnicast() && !parsed.IsPrivate() && !parsed.IsLoopback() && !parsed.IsLinkLocalUnicast() {
				public = true
				break
			}
		}
		if !public {
			return fmt.Errorf("domain %q does not resolve to a public address", domain)
		}
	}
	return nil
}

func storageDomain(domain string) string {
	domain = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(domain, ".")))
	domain = strings.ReplaceAll(domain, "*.", "_wildcard.")
	return domain
}

func firstDomain(domains []string) string {
	domains = cleanDomains(domains)
	if len(domains) == 0 {
		return ""
	}
	return domains[0]
}
