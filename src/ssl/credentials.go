package ssl

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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
	names := make([]string, 0, len(credentials))
	for name := range credentials {
		names = append(names, name)
	}
	sort.Strings(names)
	if provider != "rfc2136" {
		for _, originalName := range names {
			result[strings.TrimSpace(originalName)] = credentials[originalName]
		}
		return result
	}
	for _, canonicalPass := range []bool{false, true} {
		for _, originalName := range names {
			name := strings.TrimSpace(originalName)
			isCanonical := !strings.HasPrefix(name, "RFC2136_")
			if isCanonical != canonicalPass {
				continue
			}
			canonicalName := name
			if strings.HasPrefix(name, "RFC2136_") {
				canonicalName = "DNSUPDATE_" + strings.TrimPrefix(name, "RFC2136_")
			}
			result[canonicalName] = credentials[originalName]
		}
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
		if name == "DNSUPDATE_TSIG_FILE" {
			path, err := resolveTSIGFilePath(value, sslDir)
			if err != nil {
				return nil, err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unavailable at %s", path)
			}
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE must be a regular non-symlink file: %s", path)
			}
			file, err := os.Open(path)
			if err != nil {
				return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unreadable at %s", path)
			}
			openedInfo, statErr := file.Stat()
			closeErr := file.Close()
			if statErr != nil || closeErr != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
				return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unavailable or changed at %s", path)
			}
			if info.Mode().Perm()&0o044 != 0 {
				log.Printf("WARNING DNSUPDATE_TSIG_FILE is readable by group or others: %s", path)
			}
			environment[name] = path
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

func resolveTSIGFilePath(value, sslDir string) (string, error) {
	if filepath.IsAbs(value) {
		return value, nil
	}
	if sslDir == "" || filepath.Clean(value) != value || value == "." || value == ".." || strings.HasPrefix(value, ".."+string(os.PathSeparator)) {
		return "", errors.New("DNSUPDATE_TSIG_FILE must name a file under {config_dir}/ssl or an absolute path")
	}
	root, err := paths.ResolveAppFileTarget(sslDir)
	if err != nil {
		return "", errors.New("DNSUPDATE_TSIG_FILE directory is unavailable inside {config_dir}/ssl")
	}
	if filepath.Clean(sslDir) != filepath.Clean(root) {
		log.Printf("INFO: resolved app path %s -> %s", sslDir, root)
	}
	path := filepath.Join(root, value)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err == nil {
		relative, relErr := filepath.Rel(root, parent)
		if relErr != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
			return "", errors.New("DNSUPDATE_TSIG_FILE must resolve inside {config_dir}/ssl")
		}
		path = filepath.Join(parent, filepath.Base(path))
	} else if !os.IsNotExist(err) {
		return "", errors.New("DNSUPDATE_TSIG_FILE directory is unavailable inside {config_dir}/ssl")
	}
	return path, nil
}

// ImportRFC2136TSIGFile reads the configured RFC 2136 key file and merges its
// values into a copied provider environment. The key file path is removed so
// callers can pass the result to lego without exposing the file to the provider.
func ImportRFC2136TSIGFile(environment map[string]string, sslDir string) (map[string]string, error) {
	resolved := make(map[string]string, len(environment)+3)
	for name, value := range environment {
		resolved[name] = value
	}
	path, exists := resolved["DNSUPDATE_TSIG_FILE"]
	if !exists || strings.TrimSpace(path) == "" {
		return resolved, nil
	}
	validated, err := resolveProviderFileCredentials("rfc2136", resolved, sslDir)
	if err != nil {
		return nil, err
	}
	path = validated["DNSUPDATE_TSIG_FILE"]
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unreadable at %s", path)
	}
	openedInfo, statErr := file.Stat()
	pathInfo, pathErr := os.Lstat(path)
	if statErr != nil || pathErr != nil || !openedInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(openedInfo, pathInfo) {
		_ = file.Close()
		return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unavailable or changed at %s", path)
	}
	data, readErr := io.ReadAll(file)
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is unreadable at %s", path)
	}
	imported, err := parseRFC2136TSIGFile(data)
	if err != nil {
		return nil, fmt.Errorf("DNSUPDATE_TSIG_FILE is invalid at %s: %s", path, err)
	}
	for name, value := range imported {
		if name != "DNSUPDATE_NAMESERVER" || strings.TrimSpace(resolved[name]) == "" {
			resolved[name] = value
		}
	}
	delete(resolved, "DNSUPDATE_TSIG_FILE")
	return resolved, nil
}

var bindTSIGKeyPattern = regexp.MustCompile(`(?s)^\s*key\s+"([^"\r\n]+)"\s*\{\s*algorithm\s+([^;\s]+)\s*;\s*secret\s+"([^"\r\n]+)"\s*;\s*\}\s*;?\s*$`)

func parseRFC2136TSIGFile(data []byte) (map[string]string, error) {
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, "key ") {
		matches := bindTSIGKeyPattern.FindStringSubmatch(text)
		if len(matches) != 4 {
			return nil, errors.New("invalid BIND key format")
		}
		algorithm, err := normalizeTSIGAlgorithm(matches[2])
		if err != nil {
			return nil, err
		}
		return map[string]string{
			"DNSUPDATE_TSIG_KEY":       matches[1],
			"DNSUPDATE_TSIG_SECRET":    matches[3],
			"DNSUPDATE_TSIG_ALGORITHM": algorithm,
		}, nil
	}

	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			return nil, errors.New("unknown key file format")
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !strings.HasPrefix(name, "dns_rfc2136_") || name == "dns_rfc2136_sign_query" {
			continue
		}
		if _, duplicate := values[name]; duplicate {
			return nil, errors.New("duplicate certbot key")
		}
		values[name] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("could not read key file")
	}
	server, serverOK := values["dns_rfc2136_server"]
	name, nameOK := values["dns_rfc2136_name"]
	secret, secretOK := values["dns_rfc2136_secret"]
	if !serverOK || strings.TrimSpace(server) == "" || !nameOK || strings.TrimSpace(name) == "" || !secretOK || strings.TrimSpace(secret) == "" {
		return nil, errors.New("certbot server, name, and secret are required")
	}
	port := strings.TrimSpace(values["dns_rfc2136_port"])
	if port == "" {
		port = "53"
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return nil, errors.New("invalid certbot server port")
	}
	if strings.Contains(server, ":") && net.ParseIP(strings.Trim(server, "[]")) == nil {
		return nil, errors.New("invalid certbot server address")
	}
	nameserver := net.JoinHostPort(strings.Trim(server, "[]"), port)
	algorithmValue, algorithmOK := values["dns_rfc2136_algorithm"]
	if !algorithmOK || strings.TrimSpace(algorithmValue) == "" {
		return nil, errors.New("certbot HMAC-MD5 default is unsupported; set dns_rfc2136_algorithm")
	}
	algorithm, err := normalizeTSIGAlgorithm(algorithmValue)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"DNSUPDATE_NAMESERVER":     nameserver,
		"DNSUPDATE_TSIG_KEY":       name,
		"DNSUPDATE_TSIG_SECRET":    secret,
		"DNSUPDATE_TSIG_ALGORITHM": algorithm,
	}, nil
}

func normalizeTSIGAlgorithm(value string) (string, error) {
	algorithm := strings.ToLower(strings.TrimSpace(value))
	algorithm = strings.TrimSuffix(algorithm, ".")
	if !strings.HasPrefix(algorithm, "hmac-") {
		return "", errors.New("unsupported TSIG algorithm")
	}
	switch algorithm {
	case "hmac-sha1", "hmac-sha224", "hmac-sha256", "hmac-sha384", "hmac-sha512":
		return algorithm + ".", nil
	default:
		return "", errors.New("unsupported TSIG algorithm")
	}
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
