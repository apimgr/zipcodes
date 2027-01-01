package database

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RemoteTLSOptions contains operator-managed TLS settings for remote databases.
type RemoteTLSOptions struct {
	Mode     string
	CAFile   string
	CertFile string
	KeyFile  string
}

var postgresPasswordValue = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)(?:'(?:[^']|'')*'|[^\s]+)`)

func (options RemoteTLSOptions) tlsConfig() (*tls.Config, error) {
	mode := strings.ToLower(strings.TrimSpace(options.Mode))
	if mode == "" && options.CAFile == "" && options.CertFile == "" && options.KeyFile == "" {
		return nil, nil
	}
	if options.CertFile != "" && options.KeyFile == "" || options.CertFile == "" && options.KeyFile != "" {
		return nil, fmt.Errorf("database TLS certificate and key must both be configured")
	}
	if mode == "disable" && (options.CAFile != "" || options.CertFile != "" || options.KeyFile != "") {
		return nil, fmt.Errorf("database TLS files cannot be used when db.sslmode is disable")
	}
	verify := mode == "verify-ca" || mode == "verify-full" || options.CAFile != ""
	if mode != "" && mode != "disable" && mode != "prefer" && mode != "require" && mode != "verify-ca" && mode != "verify-full" {
		return nil, fmt.Errorf("unsupported database TLS mode %q", mode)
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: !verify} // #nosec G402 -- mode explicitly controls verification.
	if options.CAFile != "" {
		data, err := os.ReadFile(options.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read database TLS CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(data) {
			return nil, fmt.Errorf("database TLS CA file contains no certificates")
		}
		config.RootCAs = roots
	}
	if mode == "verify-ca" {
		config.InsecureSkipVerify = true // #nosec G402 -- VerifyConnection validates the certificate chain without hostname matching.
		config.VerifyConnection = func(state tls.ConnectionState) error {
			return verifyRemoteCertificateChain(state, config.RootCAs)
		}
	}
	if options.CertFile != "" {
		certificate, err := tls.LoadX509KeyPair(options.CertFile, options.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load database TLS client certificate: %w", err)
		}
		config.Certificates = []tls.Certificate{certificate}
	}
	return config, nil
}

func verifyRemoteCertificateChain(state tls.ConnectionState, roots *x509.CertPool) error {
	if len(state.PeerCertificates) == 0 {
		return fmt.Errorf("remote database did not provide a TLS certificate")
	}
	intermediates := x509.NewCertPool()
	for _, certificate := range state.PeerCertificates[1:] {
		intermediates.AddCert(certificate)
	}
	_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})
	return err
}

func postgresURLWithTLS(databaseURL string, options RemoteTLSOptions) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(options.Mode))
	if mode != "" && mode != "disable" && mode != "prefer" && mode != "require" && mode != "verify-ca" && mode != "verify-full" {
		return "", fmt.Errorf("unsupported database TLS mode %q", options.Mode)
	}
	if (options.CertFile == "") != (options.KeyFile == "") {
		return "", fmt.Errorf("database TLS certificate and key must both be configured")
	}
	if mode == "disable" && (options.CAFile != "" || options.CertFile != "" || options.KeyFile != "") {
		return "", fmt.Errorf("database TLS files cannot be used when db.sslmode is disable")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", fmt.Errorf("parse PostgreSQL URL: %w", err)
	}
	query := parsed.Query()
	if options.Mode != "" {
		query.Set("sslmode", mode)
	}
	if options.CAFile != "" {
		query.Set("sslrootcert", options.CAFile)
	}
	if options.CertFile != "" {
		query.Set("sslcert", options.CertFile)
	}
	if options.KeyFile != "" {
		query.Set("sslkey", options.KeyFile)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func postgresConfigWithTLS(connectionString string, options RemoteTLSOptions) (*pgx.ConnConfig, error) {
	mode := strings.ToLower(strings.TrimSpace(options.Mode))
	if mode != "" && mode != "disable" && mode != "prefer" && mode != "require" && mode != "verify-ca" && mode != "verify-full" {
		return nil, fmt.Errorf("unsupported database TLS mode %q", options.Mode)
	}
	parsed, err := pgx.ParseConfig(connectionString)
	if err != nil || parsed.Host == "" || parsed.User == "" {
		return nil, fmt.Errorf("PostgreSQL connection string must include host and user")
	}
	if mode == "" && options.CAFile == "" && options.CertFile == "" && options.KeyFile == "" {
		return parsed, nil
	}
	tlsConfig, err := options.tlsConfig()
	if err != nil {
		return nil, err
	}
	if tlsConfig != nil && tlsConfig.ServerName == "" {
		tlsConfig.ServerName = parsed.Host
	}
	parsed.Fallbacks = nil
	parsed.TLSConfig = tlsConfig
	if mode == "prefer" {
		parsed.Fallbacks = []*pgconn.FallbackConfig{{Host: parsed.Host, Port: parsed.Port}}
	}
	return parsed, nil
}
