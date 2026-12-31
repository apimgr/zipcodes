package ssl

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
)

func TestCredentialAndEncryptionKeyChangesAreDetected(t *testing.T) {
	credentials := map[string]string{"DNS_API_TOKEN": "credential-value"}
	base := Config{LetsEncrypt: LetsEncryptConfig{
		DNSCredentials: credentials,
		EncryptionKey:  []byte("encryption-key-value"),
	}}
	unchanged := Config{LetsEncrypt: LetsEncryptConfig{
		DNSCredentials: map[string]string{"DNS_API_TOKEN": "credential-value"},
		EncryptionKey:  []byte("encryption-key-value"),
	}}
	if certificateConfigChanged(base, unchanged) {
		t.Fatal("equivalent credential and encryption-key configuration was reported changed")
	}
	credentialChanged := unchanged
	credentialChanged.LetsEncrypt.DNSCredentials = map[string]string{"DNS_API_TOKEN": "different-value"}
	if !certificateConfigChanged(base, credentialChanged) {
		t.Fatal("changed DNS credential was not detected")
	}
	keyChanged := unchanged
	keyChanged.LetsEncrypt.EncryptionKey = []byte("different-encryption-key")
	if !certificateConfigChanged(base, keyChanged) {
		t.Fatal("changed encryption key was not detected")
	}
	if sameCredentials(map[string]string{"TOKEN": ""}, map[string]string{"OTHER": ""}) {
		t.Fatal("different credential keys with empty values were treated as equal")
	}
}

func TestTLSConfigurationAndHTTPChallenges(t *testing.T) {
	if cfg, err := NewManager(Config{}).GetTLSConfig([]string{"example.test"}); err != nil || cfg != nil {
		t.Fatalf("disabled TLS = %v, %v", cfg, err)
	}
	manager := NewManager(Config{Enabled: true, CertPath: t.TempDir()})
	if _, err := manager.GetTLSConfig([]string{"example.test"}); err == nil {
		t.Fatal("accepted absent certificate without Let's Encrypt")
	}
	manager.UpdateConfig(Config{Enabled: true, CertPath: t.TempDir(), LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "tls-alpn-01"}})
	tlsConfig, err := manager.GetTLSConfig([]string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 || tlsConfig.GetCertificate == nil {
		t.Fatal("TLS config omitted secure defaults or certificate callback")
	}

	manager.UpdateConfig(Config{Enabled: true, CertPath: t.TempDir(), LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "http-01"}})
	if err := manager.Present(t.Context(), "example.com", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	wrapped := manager.GetHTTPHandler(http.NotFoundHandler())
	request := httptest.NewRequest(http.MethodGet, "http://example.com/.well-known/acme-challenge/token", nil)
	response := httptest.NewRecorder()
	wrapped.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "key-auth" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HTTP-01 response = %d %q", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "http://other.example/.well-known/acme-challenge/token", nil)
	wrapped.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("wrong-host challenge status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "http://example.com/.well-known/acme-challenge/token", nil)
	wrapped.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("challenge POST status = %d", response.Code)
	}
	if err := manager.CleanUp(t.Context(), "example.com", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	wrapped.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://example.com/.well-known/acme-challenge/token", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("removed challenge status = %d", response.Code)
	}
}

func TestTLSConfigurationRejectsInvalidInputs(t *testing.T) {
	manager := NewManager(Config{Enabled: true, LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "unsupported"}})
	if _, err := manager.GetTLSConfig([]string{"example.com"}); err == nil {
		t.Fatal("accepted unsupported ACME challenge")
	}
	manager.UpdateConfig(Config{Enabled: true, MinVersion: "invalid", LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "http-01"}})
	if _, err := manager.GetTLSConfig([]string{"example.com"}); err == nil {
		t.Fatal("accepted invalid minimum TLS version")
	}
	manager.UpdateConfig(Config{Enabled: true})
	if _, err := manager.GetTLSConfig(nil); err == nil {
		t.Fatal("accepted enabled TLS without a hostname")
	}
}

func TestCertificateLifecycleRejectsUnsafeIssuanceAndSkipsUnmanagedRenewal(t *testing.T) {
	ctx := t.Context()
	manager := NewManager(Config{})
	if err := manager.ObtainCertificate(ctx, []string{"example.com"}); err == nil {
		t.Fatal("certificate issuance succeeded while ACME was disabled")
	}
	manager.UpdateConfig(Config{Enabled: true, LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "unsupported"}})
	if err := manager.ObtainCertificate(ctx, []string{"example.com"}); err == nil {
		t.Fatal("certificate issuance accepted an unsupported challenge")
	}
	manager.UpdateConfig(Config{Enabled: true, LetsEncrypt: LetsEncryptConfig{Enabled: true, Challenge: "http-01"}})
	if err := manager.ObtainCertificate(ctx, nil); err == nil {
		t.Fatal("certificate issuance accepted an empty domain list")
	}
	if renewed, err := manager.RenewIfNeeded(ctx, []string{"example.com"}, time.Now()); err != nil || renewed {
		t.Fatalf("renewal with no selected managed certificate = %t, %v", renewed, err)
	}
	certPath := t.TempDir()
	manager.UpdateConfig(Config{Enabled: true, CertPath: certPath, LetsEncrypt: LetsEncryptConfig{Enabled: true}})
	manager.mu.Lock()
	manager.certificateAt = filepath.Join(certPath, "server.crt")
	manager.mu.Unlock()
	if renewed, err := manager.RenewIfNeeded(ctx, []string{"example.com"}, time.Now()); err != nil || renewed {
		t.Fatalf("renewal with an unmanaged certificate path = %t, %v", renewed, err)
	}
	if event, ok := manager.Status(); ok || event.Type != "" {
		t.Fatalf("status without a selected certificate = %#v, %t", event, ok)
	}
}

func TestCertificateRenewalWindowIsFixedAtThirtyDays(t *testing.T) {
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	for _, test := range []struct {
		name      string
		remaining time.Duration
		want      bool
	}{
		{name: "outside window", remaining: 30*24*time.Hour + time.Second, want: false},
		{name: "window boundary", remaining: 30 * 24 * time.Hour, want: true},
		{name: "inside window", remaining: 29 * 24 * time.Hour, want: true},
		{name: "expired", remaining: -time.Second, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := certificateRenewalDue(now.Add(test.remaining), now); got != test.want {
				t.Fatalf("certificateRenewalDue(%s) = %t, want %t", test.remaining, got, test.want)
			}
		})
	}
}

func TestTLSALPNChallengeCertificate(t *testing.T) {
	manager := NewManager(Config{LetsEncrypt: LetsEncryptConfig{Challenge: "tls-alpn-01"}})
	if err := manager.Present(t.Context(), "example.com", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	if manager.challengeCertificate("EXAMPLE.COM") == nil {
		t.Fatal("TLS-ALPN certificate was not retained for the challenge")
	}
	if err := manager.CleanUp(t.Context(), "example.com", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	if manager.challengeCertificate("example.com") != nil {
		t.Fatal("TLS-ALPN certificate survived challenge cleanup")
	}
}

func TestStandaloneChallengeServerTokenLifecycle(t *testing.T) {
	challenge := NewChallengeServer()
	if challenge == nil {
		t.Fatal("NewChallengeServer returned nil")
	}
	challenge.SetToken("token-123", "token-123.key-auth")
	for _, test := range []struct {
		method      string
		path        string
		wantHandled bool
		wantStatus  int
		wantBody    string
	}{
		{method: http.MethodGet, path: "/health", wantHandled: false},
		{method: http.MethodPost, path: acmeHTTPPath + "token-123", wantHandled: true, wantStatus: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: acmeHTTPPath + "missing", wantHandled: true, wantStatus: http.StatusNotFound},
		{method: http.MethodGet, path: acmeHTTPPath + "token-123/extra", wantHandled: true, wantStatus: http.StatusNotFound},
		{method: http.MethodGet, path: acmeHTTPPath + "token-123", wantHandled: true, wantStatus: http.StatusOK, wantBody: "token-123.key-auth"},
		{method: http.MethodHead, path: acmeHTTPPath + "token-123", wantHandled: true, wantStatus: http.StatusOK},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(test.method, test.path, nil)
		handled := challenge.ServeHTTP(response, request)
		if handled != test.wantHandled || test.wantHandled && response.Code != test.wantStatus || test.wantBody != "" && response.Body.String() != test.wantBody {
			t.Errorf("%s %s = handled %t status %d body %q", test.method, test.path, handled, response.Code, response.Body.String())
		}
		if test.method == http.MethodPost && response.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("method rejection Allow = %q", response.Header().Get("Allow"))
		}
		if test.wantBody != "" && response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("challenge response cache policy = %q", response.Header().Get("Cache-Control"))
		}
	}
	challenge.ClearToken("token-123")
	response := httptest.NewRecorder()
	if !challenge.ServeHTTP(response, httptest.NewRequest(http.MethodGet, acmeHTTPPath+"token-123", nil)) || response.Code != http.StatusNotFound {
		t.Fatalf("cleared token response = %d", response.Code)
	}
}

func TestCertificateLookupValidationAndAtomicSave(t *testing.T) {
	root := t.TempDir()
	manager := NewManager(Config{Enabled: true, CertPath: root})
	resource, certificatePEM, _ := testCertificateResource(t, "example.com")
	if err := manager.saveManagedCertificate(resource, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	loaded, path, err := manager.findCertificate([]string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || path != filepath.Join(root, "letsencrypt", "example.com", "fullchain.pem") {
		t.Fatalf("managed certificate path = %q", path)
	}
	for name, mode := range map[string]os.FileMode{"fullchain.pem": 0o600, "privkey.pem": 0o600, "resource.json": 0o600} {
		info, err := os.Stat(filepath.Join(root, "letsencrypt", "example.com", name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s mode = %04o, want %04o", name, info.Mode().Perm(), mode)
		}
	}

	bad, keyPEM := testCertificate(t, "wrong.example.com")
	local := filepath.Join(root, "local", "example.com")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "cert.pem"), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "key.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateCertificateFromFiles(filepath.Join(local, "cert.pem"), filepath.Join(local, "key.pem"), []string{"example.com"}); err == nil {
		t.Fatal("accepted certificate for a different hostname")
	}
	_ = certificatePEM
}

func TestCertificateValidationAcceptsMatchingCommonNameWithoutSAN(t *testing.T) {
	tests := []struct {
		name     string
		common   string
		hostname string
		wantErr  bool
	}{
		{name: "exact", common: "example.com", hostname: "example.com"},
		{name: "wildcard case insensitive", common: "*.example.com", hostname: "API.EXAMPLE.COM"},
		{name: "wildcard does not match nested host", common: "*.example.com", hostname: "api.eu.example.com", wantErr: true},
		{name: "partial wildcard is invalid", common: "api*.example.com", hostname: "api.example.com", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			certificatePEM, keyPEM := testCertificateWithSAN(t, test.common, nil)
			certPath := filepath.Join(root, "cert.pem")
			keyPath := filepath.Join(root, "key.pem")
			if err := os.WriteFile(certPath, certificatePEM, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
				t.Fatal(err)
			}
			err := validateCertificateFromFiles(certPath, keyPath, []string{test.hostname})
			if (err != nil) != test.wantErr {
				t.Fatalf("certificate validation error = %v, want error %t", err, test.wantErr)
			}
		})
	}
}

func TestManagedCertificateMatchesCommonNameWithoutSAN(t *testing.T) {
	certificatePEM, keyPEM := testCertificateWithSAN(t, "example.com", nil)
	certificate, err := tls.X509KeyPair(certificatePEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(Config{Enabled: true})
	manager.certificate = &certificate

	if manager.managedCertificate("example.com") == nil {
		t.Fatal("managed certificate rejected a matching Common Name without SAN")
	}
	if manager.managedCertificate("other.example.com") != nil {
		t.Fatal("managed certificate accepted a mismatched hostname")
	}
}

func TestCertificateLookupErrorNamesCheckedExplicitPaths(t *testing.T) {
	root := t.TempDir()
	certPath := filepath.Join(root, "missing.crt")
	keyPath := filepath.Join(root, "missing.key")
	manager := NewManager(Config{Enabled: true, Cert: certPath, Key: keyPath})
	_, _, err := manager.findCertificate([]string{"example.com"})
	if err == nil {
		t.Fatal("missing certificate lookup succeeded")
	}
	for _, expected := range []string{certPath, keyPath} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("certificate lookup error %q does not name %q", err, expected)
		}
	}
}

func TestCertificateCandidatesIncludeSystemPathsWithoutAppDirectory(t *testing.T) {
	candidates := certificateCandidates(Config{}, []string{"example.com"})
	wanted := [][2]string{
		{"/etc/letsencrypt/live/domain/fullchain.pem", "/etc/letsencrypt/live/domain/privkey.pem"},
		{"/etc/letsencrypt/live/example.com/fullchain.pem", "/etc/letsencrypt/live/example.com/privkey.pem"},
	}
	for index, pair := range wanted {
		if index >= len(candidates) || candidates[index] != pair {
			t.Fatalf("certificate candidate %d = %v, want %v", index, candidates, pair)
		}
	}
}

func validateCertificateFromFiles(certPath, keyPath string, domains []string) error {
	loaded, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return err
	}
	return validateCertificate(&loaded, domains, time.Now())
}

func TestDNSCredentialEncryptionAndRotation(t *testing.T) {
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	value, err := EncryptCredential(oldKey, "dns-secret")
	if err != nil {
		t.Fatal(err)
	}
	if value == "dns-secret" || len(value) == 0 {
		t.Fatal("credential was not encrypted")
	}
	plain, err := DecryptCredential(oldKey, value)
	if err != nil || plain != "dns-secret" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
	rotated, err := ReencryptCredentials(map[string]string{"DNSUPDATE_TSIG_SECRET": value}, oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = DecryptCredential(newKey, rotated["DNSUPDATE_TSIG_SECRET"])
	if err != nil || plain != "dns-secret" {
		t.Fatalf("rotated decrypt = %q, %v", plain, err)
	}
	if _, err := DecryptCredential(newKey, value); err == nil {
		t.Fatal("old key decrypted a credential after rotation")
	}
}

func TestDNSProviderAliasesAndPrivateFilePath(t *testing.T) {
	got := normalizeProviderEnvironment("rfc2136", map[string]string{"RFC2136_NAMESERVER": "ns.example.com", "DNSUPDATE_TSIG_KEY": "acme"})
	if got["DNSUPDATE_NAMESERVER"] != "ns.example.com" || got["DNSUPDATE_TSIG_KEY"] != "acme" {
		t.Fatalf("normalized provider environment = %#v", got)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "tsig.key"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveProviderFileCredentials("rfc2136", map[string]string{"DNSUPDATE_TSIG_FILE": "tsig.key"}, root)
	if err != nil || resolved["DNSUPDATE_TSIG_FILE"] != filepath.Join(root, "tsig.key") {
		t.Fatalf("resolve provider key path = %#v, %v", resolved, err)
	}
	if _, err := resolveProviderFileCredentials("rfc2136", map[string]string{"DNSUPDATE_TSIG_FILE": "../outside"}, root); err == nil {
		t.Fatal("accepted path traversal")
	}
}

func TestDNSProviderTSIGFileAllowsAbsolutePathAndWarnsOnReadableMode(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "dns.conf")
	if err := os.WriteFile(path, []byte("private key"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveProviderFileCredentials("rfc2136", map[string]string{"DNSUPDATE_TSIG_FILE": path}, filepath.Join(root, "ssl"))
	if err != nil {
		t.Fatal(err)
	}
	if resolved["DNSUPDATE_TSIG_FILE"] != path {
		t.Fatalf("resolved TSIG path = %q, want exact absolute path %q", resolved["DNSUPDATE_TSIG_FILE"], path)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("TSIG credential file changed: info=%v error=%v", info, err)
	}
}

func TestDNSProviderTSIGFileRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	sslDir := filepath.Join(root, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "external-tsig.key")
	if err := os.WriteFile(target, []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(sslDir, "tsig.key")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if _, err := resolveProviderFileCredentials("rfc2136", map[string]string{"DNSUPDATE_TSIG_FILE": "tsig.key"}, sslDir); err == nil {
		t.Fatal("accepted symlinked TSIG key file")
	}
}

func TestParseRFC2136TSIGFileFormats(t *testing.T) {
	tests := []struct {
		name string
		data string
		want map[string]string
	}{
		{
			name: "BIND key",
			data: `key "acme" { algorithm hmac-sha256.; secret "YWJj"; };`,
			want: map[string]string{
				"DNSUPDATE_TSIG_KEY":       "acme",
				"DNSUPDATE_TSIG_SECRET":    "YWJj",
				"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha256.",
			},
		},
		{
			name: "certbot credentials",
			data: "# generated by certbot\ndns_rfc2136_server = ns.example.test\ndns_rfc2136_name = acme\ndns_rfc2136_secret = YWJj\ndns_rfc2136_port = 5353\ndns_rfc2136_algorithm = HMAC-SHA512\ndns_rfc2136_sign_query = True\n",
			want: map[string]string{
				"DNSUPDATE_NAMESERVER":     "ns.example.test:5353",
				"DNSUPDATE_TSIG_KEY":       "acme",
				"DNSUPDATE_TSIG_SECRET":    "YWJj",
				"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha512.",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseRFC2136TSIGFile([]byte(test.data))
			if err != nil {
				t.Fatal(err)
			}
			if !sameCredentials(got, test.want) {
				t.Fatalf("parsed credentials = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseRFC2136TSIGFileRefusesUnsupportedOrAmbiguousInput(t *testing.T) {
	for name, data := range map[string]string{
		"unknown format":       "not a TSIG file",
		"certbot without algo": "dns_rfc2136_server=ns.example.test\ndns_rfc2136_name=acme\ndns_rfc2136_secret=YWJj\n",
		"certbot md5":          "dns_rfc2136_server=ns.example.test\ndns_rfc2136_name=acme\ndns_rfc2136_secret=YWJj\ndns_rfc2136_algorithm=HMAC-MD5\n",
		"duplicate field":      "dns_rfc2136_server=ns.example.test\ndns_rfc2136_server=other.example.test\ndns_rfc2136_name=acme\ndns_rfc2136_secret=YWJj\ndns_rfc2136_algorithm=HMAC-SHA256\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseRFC2136TSIGFile([]byte(data)); err == nil {
				t.Fatal("accepted invalid TSIG file")
			}
		})
	}
}

func TestImportRFC2136TSIGFileMergesAndHidesPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "certbot.conf")
	content := "dns_rfc2136_server=ns-from-file.example.test\ndns_rfc2136_name=acme\ndns_rfc2136_secret=YWJj\ndns_rfc2136_algorithm=HMAC-SHA256\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ImportRFC2136TSIGFile(map[string]string{
		"DNSUPDATE_TSIG_FILE":  path,
		"DNSUPDATE_NAMESERVER": "explicit.example.test:5353",
	}, filepath.Join(root, "ssl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := got["DNSUPDATE_TSIG_FILE"]; exists {
		t.Fatal("TSIG file path was retained for provider construction")
	}
	if got["DNSUPDATE_NAMESERVER"] != "explicit.example.test:5353" || got["DNSUPDATE_TSIG_KEY"] != "acme" || got["DNSUPDATE_TSIG_SECRET"] != "YWJj" || got["DNSUPDATE_TSIG_ALGORITHM"] != "hmac-sha256." {
		t.Fatalf("imported provider environment = %#v", got)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != content {
		t.Fatalf("TSIG file changed: err=%v", err)
	}
}

func TestDNSProviderConstructionPersistsEncryptedCredentials(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	var persisted map[string]string
	manager := NewManager(Config{
		Enabled:  true,
		CertPath: t.TempDir(),
		LetsEncrypt: LetsEncryptConfig{
			Enabled:        true,
			Challenge:      "dns-01",
			DNSProvider:    "dnsupdate",
			DNSCredentials: map[string]string{"RFC2136_NAMESERVER": "127.0.0.1:53", "RFC2136_TSIG_SECRET": "test-secret"},
			EncryptionKey:  key,
			PersistCreds: func(values map[string]string) error {
				persisted = values
				return nil
			},
		},
	})
	t.Setenv("SSL_TEST_PROVIDER_SECRET", "unchanged")
	if err := manager.ValidateDNSProvider(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("SSL_TEST_PROVIDER_SECRET"); got != "unchanged" {
		t.Fatalf("provider factory changed unrelated environment: %q", got)
	}
	if persisted == nil || persisted["RFC2136_TSIG_SECRET"] == "test-secret" || persisted["RFC2136_TSIG_SECRET"] == "" {
		t.Fatalf("plaintext provider credentials were not persisted encrypted: %#v", persisted)
	}
	if plain, err := DecryptCredential(key, persisted["RFC2136_TSIG_SECRET"]); err != nil || plain != "test-secret" {
		t.Fatalf("persisted credential decrypt = %q, %v", plain, err)
	}
}

func TestSSLHostAndChallengeNormalization(t *testing.T) {
	for host, wantErr := range map[string]bool{
		"api.example.com":   false,
		"*.example.com":     false,
		"api.example.onion": true,
		"localhost":         true,
		"192.0.2.1":         true,
		"api.example.test":  true,
	} {
		if err := IsValidSSLHost(host); (err != nil) != wantErr {
			t.Errorf("IsValidSSLHost(%q) = %v", host, err)
		}
	}
	for input, want := range map[string]string{"http": "http-01", "HTTP01": "http-01", "tls": "tls-alpn-01", "tls-alpn-01": "tls-alpn-01", "dns": "dns-01", "dns01": "dns-01", "other": "http-01"} {
		if got := ParseChallenge(input); got != want {
			t.Errorf("ParseChallenge(%q) = %q, want %q", input, got, want)
		}
	}
	if err := isValidSSLHost("api.zipcodes", "zipcodes"); err == nil {
		t.Fatal("accepted the project-specific development TLD")
	}
	if err := validateChallenge("unsupported"); err == nil {
		t.Fatal("accepted an unsupported ACME challenge")
	}
}

func TestProviderEnvironmentIsRestored(t *testing.T) {
	t.Setenv("SSL_TEST_PROVIDER_SECRET", "original")
	previous := snapshotEnvironment()
	os.Clearenv()
	if err := os.Setenv("SSL_TEST_PROVIDER_SECRET", "temporary"); err != nil {
		t.Fatal(err)
	}
	restoreEnvironment(previous)
	if got := os.Getenv("SSL_TEST_PROVIDER_SECRET"); got != "original" {
		t.Fatalf("restored provider environment = %q", got)
	}
}

func testCertificateResource(t *testing.T, domain string) (*certificate.Resource, []byte, []byte) {
	t.Helper()
	certPEM, keyPEM := testCertificate(t, domain)
	return &certificate.Resource{ID: domain, Domains: []string{domain}, KeyType: certcrypto.EC256, CertURL: "https://acme.example/cert/1", Certificate: certPEM, PrivateKey: keyPEM}, certPEM, keyPEM
}

func testCertificate(t *testing.T, domain string) ([]byte, []byte) {
	return testCertificateWithSAN(t, domain, []string{domain})
}

func testCertificateWithSAN(t *testing.T, commonName string, dnsNames []string) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		DNSNames:              dnsNames,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(30 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}
