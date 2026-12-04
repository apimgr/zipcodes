package security

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

// EncryptArmoredToPublicKey validates an armored OpenPGP key and encrypts one
// message for its encryption-capable recipient keys.
func EncryptArmoredToPublicKey(publicKey, message []byte) ([]byte, error) {
	entities, err := ReadArmoredPublicKey(publicKey)
	if err != nil || len(entities) == 0 {
		return nil, fmt.Errorf("invalid OpenPGP public key")
	}
	var output bytes.Buffer
	armored, err := armor.Encode(&output, "PGP MESSAGE", nil)
	if err != nil {
		return nil, fmt.Errorf("initialize OpenPGP message: %w", err)
	}
	writer, err := openpgp.Encrypt(armored, entities, nil, nil, nil)
	if err != nil {
		_ = armored.Close()
		return nil, fmt.Errorf("encrypt OpenPGP message: %w", err)
	}
	if _, err := writer.Write(message); err != nil {
		_ = writer.Close()
		_ = armored.Close()
		return nil, fmt.Errorf("write OpenPGP message: %w", err)
	}
	if err := writer.Close(); err != nil {
		_ = armored.Close()
		return nil, fmt.Errorf("finish OpenPGP message: %w", err)
	}
	if err := armored.Close(); err != nil {
		return nil, fmt.Errorf("finish armored OpenPGP message: %w", err)
	}
	return output.Bytes(), nil
}

// EncryptArmoredToKeySource accepts either armored public-key bytes or a vetted HTTPS key URL.
func EncryptArmoredToKeySource(ctx context.Context, source, message []byte) ([]byte, error) {
	if IsPublicKeyURL(string(source)) {
		publicKey, err := FetchArmoredPublicKey(ctx, strings.TrimSpace(string(source)))
		if err != nil {
			return nil, err
		}
		source = publicKey
	}
	return EncryptArmoredToPublicKey(source, message)
}

// FetchArmoredPublicKey retrieves HTTPS key material without following redirects
// or connecting to a private, loopback, link-local, or otherwise non-public IP.
func FetchArmoredPublicKey(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if len(rawURL) > 2048 || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("invalid OpenPGP key URL")
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "443"
	}
	if port != "443" {
		return nil, fmt.Errorf("OpenPGP key URL must use port 443")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, fmt.Errorf("resolve OpenPGP key host")
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		ip := address.IP
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return nil, fmt.Errorf("OpenPGP key host resolved to a non-public address")
		}
		ips = append(ips, ip)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var last error
		for _, ip := range ips {
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create OpenPGP key request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenPGP key: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OpenPGP key server returned HTTP %s", response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16*1024+1))
	if err != nil {
		return nil, fmt.Errorf("read OpenPGP key: %w", err)
	}
	if len(body) > 16*1024 {
		return nil, fmt.Errorf("OpenPGP key is too large")
	}
	return body, nil
}

// IsPublicKeyURL reports whether a researcher key value is an HTTPS URL.
func IsPublicKeyURL(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "https://")
}

// ReadArmoredPublicKey parses an armored public key and rejects private-key input.
func ReadArmoredPublicKey(publicKey []byte) (openpgp.EntityList, error) {
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil {
		return nil, err
	}
	for _, entity := range entities {
		if entity == nil || entity.PrimaryKey == nil || entity.PrivateKey != nil {
			return nil, fmt.Errorf("expected public key material only")
		}
		for _, subkey := range entity.Subkeys {
			if subkey.PrivateKey != nil {
				return nil, fmt.Errorf("expected public key material only")
			}
		}
	}
	return entities, nil
}
