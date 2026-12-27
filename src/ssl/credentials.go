package ssl

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/apimgr/zipcodes/src/paths"
)

type envValue struct {
	value  string
	exists bool
}

// EncryptCredential encrypts a provider credential using an AES-256-GCM key.
// The key is supplied by the application from server.security.encryption_key.
func EncryptCredential(key []byte, value string) (string, error) {
	if len(key) != 32 {
		return "", errors.New("DNS credential encryption key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ciphertext := aead.Seal(nonce, nonce, []byte(value), nil)
	return credentialPrefix + base64.StdEncoding.EncodeToString(ciphertext), nil
}

// DecryptCredential decrypts an enc:v1 DNS credential without modifying input.
func DecryptCredential(key []byte, value string) (string, error) {
	if !strings.HasPrefix(value, credentialPrefix) {
		return "", errors.New("DNS credential is not encrypted")
	}
	if len(key) != 32 {
		return "", errors.New("DNS credential encryption key must be 32 bytes")
	}
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, credentialPrefix))
	if err != nil {
		return "", errors.New("DNS credential encoding is invalid")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(encoded) < aead.NonceSize()+aead.Overhead() {
		return "", errors.New("DNS credential ciphertext is truncated")
	}
	nonce := encoded[:aead.NonceSize()]
	plain, err := aead.Open(nil, nonce, encoded[aead.NonceSize():], nil)
	if err != nil {
		return "", errors.New("DNS credential could not be decrypted")
	}
	return string(plain), nil
}

func decodeDNSCredentials(cfg LetsEncryptConfig) (map[string]string, map[string]string, error) {
	plain := make(map[string]string, len(cfg.DNSCredentials))
	stored := make(map[string]string, len(cfg.DNSCredentials))
	needsPersistence := false
	for name, value := range cfg.DNSCredentials {
		if !envNamePattern.MatchString(name) {
			return nil, nil, fmt.Errorf("invalid DNS provider credential variable name %q", name)
		}
		if strings.HasPrefix(value, credentialPrefix) {
			decrypted, err := DecryptCredential(cfg.EncryptionKey, value)
			if err != nil {
				return nil, nil, fmt.Errorf("decrypt DNS provider credential %s: %w", name, err)
			}
			plain[name] = decrypted
			stored[name] = value
			continue
		}
		if len(cfg.EncryptionKey) != 32 {
			return nil, nil, fmt.Errorf("server.security.encryption_key is required to store DNS credential %s", name)
		}
		encrypted, err := EncryptCredential(cfg.EncryptionKey, value)
		if err != nil {
			return nil, nil, fmt.Errorf("encrypt DNS provider credential %s: %w", name, err)
		}
		plain[name] = value
		stored[name] = encrypted
		needsPersistence = true
	}
	if needsPersistence && cfg.PersistCreds == nil {
		return nil, nil, errors.New("plaintext DNS credentials cannot be used until the encrypted values are persisted to the configuration file")
	}
	if needsPersistence {
		return plain, stored, nil
	}
	return plain, nil, nil
}

var envNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,127}$`)

func sameCredentials(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for name, value := range left {
		other, exists := right[name]
		if !exists || subtle.ConstantTimeCompare([]byte(value), []byte(other)) != 1 {
			return false
		}
	}
	return true
}

func normalizeProviderEnvironment(provider string, credentials map[string]string) map[string]string {
	result := make(map[string]string, len(credentials)+2)
	for name, value := range credentials {
		name = strings.TrimSpace(name)
		if provider == "rfc2136" && strings.HasPrefix(name, "RFC2136_") {
			name = "DNSUPDATE_" + strings.TrimPrefix(name, "RFC2136_")
		}
		result[name] = value
	}
	return result
}

func resolveProviderFileCredentials(provider string, environment map[string]string, sslDir string) (map[string]string, error) {
	if provider != "rfc2136" {
		return environment, nil
	}
	for _, name := range []string{"DNSUPDATE_TSIG_FILE", "DNSUPDATE_TSIG_GSS_KEYTAB_FILE"} {
		value, exists := environment[name]
		if !exists || value == "" {
			continue
		}
		if sslDir == "" || filepath.IsAbs(value) || filepath.Clean(value) != value || value == "." || strings.HasPrefix(value, ".."+string(os.PathSeparator)) || value == ".." {
			return nil, fmt.Errorf("%s must name a file inside {config_dir}/ssl", name)
		}
		root, err := paths.ResolveAppFileTarget(sslDir)
		if err != nil {
			return nil, fmt.Errorf("%s must name a file inside {config_dir}/ssl", name)
		}
		if filepath.Clean(sslDir) != filepath.Clean(root) {
			log.Printf("INFO: resolved app path %s -> %s", sslDir, root)
		}
		path := filepath.Join(root, value)
		resolved, err := paths.ResolveAppFileTarget(path)
		if err != nil {
			return nil, fmt.Errorf("%s file is unavailable inside {config_dir}/ssl", name)
		}
		if filepath.Clean(path) != filepath.Clean(resolved) {
			log.Printf("INFO: resolved app path %s -> %s", path, resolved)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("%s file is unavailable inside {config_dir}/ssl", name)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s file must be a regular owner-only file inside {config_dir}/ssl", name)
		}
		environment[name] = resolved
	}
	return environment, nil
}

// ReencryptCredentials rotates encrypted provider values without exposing any
// credential in its returned error messages.
func ReencryptCredentials(values map[string]string, oldKey, newKey []byte) (map[string]string, error) {
	result := make(map[string]string, len(values))
	for name, value := range values {
		plain := value
		if strings.HasPrefix(value, credentialPrefix) {
			var err error
			plain, err = DecryptCredential(oldKey, value)
			if err != nil {
				return nil, fmt.Errorf("rotate DNS credential %s: decrypt failed", name)
			}
		}
		encrypted, err := EncryptCredential(newKey, plain)
		if err != nil {
			return nil, fmt.Errorf("rotate DNS credential %s: encrypt failed", name)
		}
		result[name] = encrypted
	}
	return result, nil
}

func snapshotEnvironment() map[string]envValue {
	entries := os.Environ()
	previous := make(map[string]envValue, len(entries))
	for _, entry := range entries {
		name, value, found := strings.Cut(entry, "=")
		if found {
			previous[name] = envValue{value: value, exists: true}
		}
	}
	return previous
}

func restoreEnvironment(previous map[string]envValue) {
	os.Clearenv()
	for name, value := range previous {
		if value.exists {
			_ = os.Setenv(name, value.value)
		}
	}
}

func safeDNSProviderError(provider string, err error, credentials map[string]string) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	variables := providerVariable.FindAllString(message, -1)
	unique := make(map[string]struct{}, len(variables))
	for _, variable := range variables {
		if strings.Contains(variable, "_") {
			containsCredential := false
			for _, credential := range credentials {
				if credential != "" && (strings.Contains(variable, credential) || strings.Contains(credential, variable)) {
					containsCredential = true
					break
				}
			}
			if containsCredential {
				continue
			}
			unique[variable] = struct{}{}
		}
	}
	if len(unique) == 0 {
		return fmt.Errorf("DNS provider %q configuration is invalid; check the provider's required credential variable names", provider)
	}
	values := make([]string, 0, len(unique))
	for variable := range unique {
		values = append(values, variable)
	}
	sort.Strings(values)
	return fmt.Errorf("DNS provider %q configuration is invalid for variable(s): %s", provider, strings.Join(values, ", "))
}
