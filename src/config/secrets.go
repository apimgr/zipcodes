package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/ssl"
	"gopkg.in/yaml.v3"
)

type SecretsConfig struct {
	Server        SecretServerConfig `yaml:"server"`
	Data          SecretDataConfig   `yaml:"data"`
	GeneratedKeys []string           `yaml:"-"`
	Unavailable   bool               `yaml:"-"`
	ErrorLine     int                `yaml:"-"`
	InvalidToken  bool               `yaml:"-"`
}

type SecretDataConfig struct {
	CVE SecretCVEConfig `yaml:"cve"`
}

type SecretCVEConfig struct {
	APIKey string `yaml:"api_key"`
}

type SecretServerConfig struct {
	Token         string                    `yaml:"token"`
	Database      SecretDatabaseConfig      `yaml:"database"`
	Cache         SecretCacheConfig         `yaml:"cache"`
	Backup        SecretBackupConfig        `yaml:"backup"`
	Security      SecretSecurityConfig      `yaml:"security"`
	Pages         SecretPagesConfig         `yaml:"pages"`
	Metrics       SecretMetricsConfig       `yaml:"metrics"`
	Logs          SecretLoggingConfig       `yaml:"logs"`
	Notifications SecretNotificationsConfig `yaml:"notifications"`
	Contact       SecretServerContactConfig `yaml:"contact"`
	SSL           SecretSSLConfig           `yaml:"ssl"`
}

type SecretLoggingConfig struct {
	Remote SecretRemoteLoggingConfig `yaml:"remote"`
}

type SecretRemoteLoggingConfig struct {
	Loki SecretLokiLoggingConfig `yaml:"loki"`
}

type SecretLokiLoggingConfig struct {
	Auth SecretLokiLoggingAuthConfig `yaml:"auth"`
}

type SecretLokiLoggingAuthConfig struct {
	BearerToken string `yaml:"bearer_token"`
	Username    string `yaml:"username"`
	Password    string `yaml:"password"`
}

type SecretSSLConfig struct {
	LetsEncrypt SecretLetsEncryptConfig `yaml:"letsencrypt"`
}

type SecretLetsEncryptConfig struct {
	DNSCredentials map[string]string `yaml:"dns_credentials"`
}

type SecretServerContactConfig struct {
	Admin    SecretContactRoleConfig `yaml:"admin"`
	Security SecretContactRoleConfig `yaml:"security"`
	Abuse    SecretContactRoleConfig `yaml:"abuse"`
	General  SecretContactRoleConfig `yaml:"general"`
}

type SecretContactRoleConfig struct {
	Webhooks map[string]string `yaml:"webhooks"`
}

type SecretPagesConfig struct {
	Contact SecretContactPageConfig `yaml:"contact"`
}

type SecretContactPageConfig struct {
	CaptchaSecretKey string `yaml:"captcha_secret_key"`
}

type SecretNotificationsConfig struct {
	Email SecretEmailConfig `yaml:"email"`
}

type SecretEmailConfig struct {
	SMTP SecretSMTPConfig `yaml:"smtp"`
}

type SecretSMTPConfig struct {
	Password string `yaml:"password"`
}

type SecretDatabaseConfig struct {
	Token string `yaml:"token"`
	URL   string `yaml:"url"`
}

type SecretCacheConfig struct {
	Password string `yaml:"password"`
	URL      string `yaml:"url"`
}

type SecretBackupConfig struct {
	EncryptionPassword string `yaml:"encryption_password"`
}

type SecretMetricsConfig struct {
	Auth SecretMetricsAuth `yaml:"auth"`
}

type SecretMetricsAuth struct {
	Tokens SecretMetricsTokens `yaml:"tokens"`
}

type SecretMetricsTokens struct {
	Prometheus string `yaml:"prometheus"`
	Grafana    string `yaml:"grafana"`
	Loki       string `yaml:"loki"`
}

type SecretSecurityConfig struct {
	EncryptionKey        string `yaml:"encryption_key"`
	EncryptionKeyVersion int    `yaml:"encryption_key_version"`
}

var (
	secretDisclosureMu sync.Mutex
	firstStartToken    string
)

func loadSecrets(path string) (SecretsConfig, error) {
	var secrets SecretsConfig
	if err := secureSecretsPermissions(path, os.Chmod, projectpaths.WarnReadOnlyConfigPathOnce); err != nil {
		return secrets, err
	}
	data, err := os.ReadFile(path)
	if err == nil {
		if secrets, err = decodeSecretsConfig(data, path); err != nil {
			line := secretsParseErrorLine(data)
			log.Printf("ERROR: secrets.yml:%d is unparseable; secrets are unavailable", line)
			return SecretsConfig{Unavailable: true, ErrorLine: line}, nil
		}
	} else if !os.IsNotExist(err) {
		return secrets, err
	}
	generated := false
	disclosure := ""
	if strings.TrimSpace(secrets.Server.Token) == "" {
		token, err := randomToken("adm_")
		if err != nil {
			return secrets, err
		}
		secrets.Server.Token = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.token")
		disclosure = token
		generated = true
	} else if secrets.InvalidToken {
		log.Print("ERROR: invalid server.token in secrets.yml; operator authentication is disabled")
	}
	if strings.TrimSpace(secrets.Server.Security.EncryptionKey) == "" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return secrets, fmt.Errorf("generate encryption key: %w", err)
		}
		secrets.Server.Security.EncryptionKey = hex.EncodeToString(key)
		secrets.Server.Security.EncryptionKeyVersion = 1
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.security.encryption_key")
		generated = true
	}
	if strings.TrimSpace(secrets.Server.Metrics.Auth.Tokens.Prometheus) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Server.Metrics.Auth.Tokens.Prometheus = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.metrics.auth.tokens.prometheus")
		generated = true
	}
	if strings.TrimSpace(secrets.Server.Metrics.Auth.Tokens.Grafana) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Server.Metrics.Auth.Tokens.Grafana = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.metrics.auth.tokens.grafana")
		generated = true
	}
	if strings.TrimSpace(secrets.Server.Metrics.Auth.Tokens.Loki) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Server.Metrics.Auth.Tokens.Loki = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.metrics.auth.tokens.loki")
		generated = true
	}
	if generated || err != nil {
		if err := writeSecretsAtomic(path, secrets); err != nil {
			return secrets, err
		}
	}
	if disclosure != "" {
		secretDisclosureMu.Lock()
		firstStartToken = disclosure
		secretDisclosureMu.Unlock()
	}
	return secrets, nil
}

func ValidOperatorToken(token string) bool {
	if len(token) != len("adm_")+32 || !strings.HasPrefix(token, "adm_") {
		return false
	}
	for _, character := range token[len("adm_"):] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", character) {
			return false
		}
	}
	return true
}

func secretsParseErrorLine(data []byte) int {
	var value any
	if err := yaml.Unmarshal(data, &value); err != nil {
		var yamlError *yaml.TypeError
		if errors.As(err, &yamlError) {
			for _, detail := range yamlError.Errors {
				if line := yamlErrorLine(detail); line > 0 {
					return line
				}
			}
		}
		if line := yamlErrorLine(err.Error()); line > 0 {
			return line
		}
	}
	return 1
}

func yamlErrorLine(message string) int {
	const marker = "line "
	index := strings.LastIndex(message, marker)
	if index < 0 {
		return 0
	}
	fields := strings.Fields(message[index+len(marker):])
	if len(fields) == 0 {
		return 0
	}
	line, err := strconv.Atoi(strings.TrimRight(fields[0], ":,"))
	if err != nil {
		return 0
	}
	return line
}

func secureSecretsPermissions(path string, chmod func(string, os.FileMode) error, warn func(string)) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect secrets file %s: %w", filepath.Base(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("secrets path %s is not a regular file", filepath.Base(path))
	}
	if info.Mode().Perm() == 0o600 {
		return nil
	}
	if err := chmod(path, 0o600); err == nil {
		return nil
	} else if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("secrets file %s cannot be secured: %w", filepath.Base(path), err)
	}
	warn(path)
	return nil
}

// ReadSecretsReadOnly parses an existing secrets file without generating,
// persisting, or repairing any secret values.
func ReadSecretsReadOnly(path string) (SecretsConfig, error) {
	return readSecretsReadOnly(path, os.Chmod, projectpaths.WarnReadOnlyConfigPathOnce)
}

func readSecretsReadOnly(path string, chmod func(string, os.FileMode) error, warn func(string)) (SecretsConfig, error) {
	if err := secureSecretsPermissions(path, chmod, warn); err != nil {
		return SecretsConfig{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SecretsConfig{}, nil
		}
		return SecretsConfig{}, err
	}
	secrets, err := decodeSecretsConfig(data, path)
	if err != nil {
		return SecretsConfig{}, err
	}
	return expandSecretsEnvironment(secrets), nil
}

func decodeSecretsConfig(data []byte, path string) (SecretsConfig, error) {
	values, err := decodeConfigMap(data, path, true)
	if err != nil {
		return SecretsConfig{}, err
	}
	defaultData, err := yaml.Marshal(SecretsConfig{})
	if err != nil {
		return SecretsConfig{}, err
	}
	var defaults map[string]any
	if err := yaml.Unmarshal(defaultData, &defaults); err != nil {
		return SecretsConfig{}, err
	}
	sources := []string{path}
	normalizeConfigStruct(values, defaults, reflect.TypeOf(SecretsConfig{}), "", sources)
	encoded, err := yaml.Marshal(values)
	if err != nil {
		return SecretsConfig{}, err
	}
	var secrets SecretsConfig
	if err := yaml.Unmarshal(encoded, &secrets); err != nil {
		return SecretsConfig{}, invalidYAMLFileError(path)
	}
	if strings.TrimSpace(secrets.Server.Token) != "" && !ValidOperatorToken(secrets.Server.Token) {
		secrets.InvalidToken = true
	}
	return secrets, nil
}

func applySecretDNSCredentials(cfg *ServerConfig) {
	if cfg == nil || len(cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials) == 0 {
		return
	}
	if cfg.Server.SSL.LetsEncrypt.DNSCredentials == nil {
		cfg.Server.SSL.LetsEncrypt.DNSCredentials = make(map[string]string)
	}
	for name, value := range cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials {
		cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = value
	}
}

func ensureContactWebhookSecrets(secrets *SecretsConfig, contacts ServerContactConfig) (bool, error) {
	if secrets == nil {
		return false, fmt.Errorf("configuration secrets are nil")
	}
	roles := []struct {
		name string
		urls map[string]string
		keys *SecretContactRoleConfig
	}{
		{"admin", contacts.Admin.Webhooks, &secrets.Server.Contact.Admin},
		{"security", contacts.Security.Webhooks, &secrets.Server.Contact.Security},
		{"abuse", contacts.Abuse.Webhooks, &secrets.Server.Contact.Abuse},
		{"general", contacts.General.Webhooks, &secrets.Server.Contact.General},
	}
	changed := false
	for _, role := range roles {
		if role.keys.Webhooks == nil {
			role.keys.Webhooks = map[string]string{}
		}
		for name, endpoint := range role.urls {
			if strings.TrimSpace(endpoint) == "" {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(name)) + "_secret"
			if strings.TrimSpace(role.keys.Webhooks[key]) != "" {
				continue
			}
			value := make([]byte, 32)
			if _, err := rand.Read(value); err != nil {
				return changed, fmt.Errorf("generate %s webhook secret: %w", role.name, err)
			}
			role.keys.Webhooks[key] = hex.EncodeToString(value)
			secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.contact."+role.name+".webhooks."+key)
			changed = true
		}
	}
	return changed, nil
}

func applySecretContactWebhookURLs(cfg *ServerConfig, secrets SecretsConfig) {
	if cfg == nil {
		return
	}
	roles := []struct {
		configured *ContactRoleConfig
		stored     map[string]string
	}{
		{&cfg.Server.Contact.Admin, secrets.Server.Contact.Admin.Webhooks},
		{&cfg.Server.Contact.Security, secrets.Server.Contact.Security.Webhooks},
		{&cfg.Server.Contact.Abuse, secrets.Server.Contact.Abuse.Webhooks},
		{&cfg.Server.Contact.General, secrets.Server.Contact.General.Webhooks},
	}
	for _, role := range roles {
		for name, endpoint := range role.stored {
			if strings.HasSuffix(name, "_secret") {
				continue
			}
			if role.configured.Webhooks == nil {
				role.configured.Webhooks = map[string]string{}
			}
			role.configured.Webhooks[name] = endpoint
		}
	}
}

func randomToken(prefix string) (string, error) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	value := make([]byte, 32)
	buffer := make([]byte, 64)
	for filled := 0; filled < len(value); {
		if _, err := rand.Read(buffer); err != nil {
			return "", err
		}
		for _, candidate := range buffer {
			if candidate >= 248 {
				continue
			}
			value[filled] = alphabet[int(candidate)%len(alphabet)]
			filled++
			if filled == len(value) {
				break
			}
		}
	}
	return prefix + string(value), nil
}

func writeSecretsAtomic(path string, secrets SecretsConfig) error {
	data, err := marshalYAMLIndent(secrets)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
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
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

// RotateAtRestEncryptionKey atomically replaces the at-rest key and re-encrypts
// the DNS provider credentials stored beside it.
func RotateAtRestEncryptionKey(path string, key []byte) (map[string]string, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("at-rest encryption key must be 32 bytes")
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		return nil, fmt.Errorf("load secrets for key rotation: %w", err)
	}
	credentials := secrets.Server.SSL.LetsEncrypt.DNSCredentials
	if len(credentials) > 0 {
		oldKey, decodeErr := hex.DecodeString(secrets.Server.Security.EncryptionKey)
		if decodeErr != nil {
			return nil, fmt.Errorf("decode previous at-rest key for DNS credential rotation")
		}
		rotated, rotateErr := ssl.ReencryptCredentials(credentials, oldKey, key)
		if rotateErr != nil {
			return nil, fmt.Errorf("re-encrypt DNS provider credentials: %w", rotateErr)
		}
		credentials = rotated
		secrets.Server.SSL.LetsEncrypt.DNSCredentials = rotated
	}
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(key)
	secrets.Server.Security.EncryptionKeyVersion++
	if secrets.Server.Security.EncryptionKeyVersion < 1 {
		secrets.Server.Security.EncryptionKeyVersion = 1
	}
	if err := writeSecretsAtomic(path, secrets); err != nil {
		return nil, fmt.Errorf("write rotated secrets atomically: %w", err)
	}
	return credentials, nil
}

// SaveAtRestEncryptionKey atomically replaces the canonical at-rest key and
// its dependent DNS credentials in secrets.yml.
func SaveAtRestEncryptionKey(path string, key []byte) error {
	_, err := RotateAtRestEncryptionKey(path, key)
	return err
}

func TakeFirstStartToken() string {
	secretDisclosureMu.Lock()
	defer secretDisclosureMu.Unlock()
	token := firstStartToken
	firstStartToken = ""
	return token
}
