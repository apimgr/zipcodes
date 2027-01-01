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
	Server        SecretServerConfig        `yaml:"server"`
	Security      SecretSecurityConfig      `yaml:"security"`
	Page          SecretPagesConfig         `yaml:"page"`
	Contact       SecretServerContactConfig `yaml:"contact"`
	SSL           SecretSSLConfig           `yaml:"ssl"`
	Backup        SecretBackupConfig        `yaml:"backup"`
	Database      SecretDatabaseConfig      `yaml:"db"`
	Metrics       SecretRootMetricsConfig   `yaml:"metric"`
	Notify        SecretNotifyConfig        `yaml:"notify"`
	GeneratedKeys []string                  `yaml:"-"`
	Unavailable   bool                      `yaml:"-"`
	ErrorLine     int                       `yaml:"-"`
	InvalidToken  bool                      `yaml:"-"`
}

type secretsConfigYAML SecretsConfig

func (secrets SecretsConfig) MarshalYAML() (any, error) {
	encoded := secretsConfigYAML(secrets)
	encoded.Database = secrets.Server.Database
	encoded.Database.Cache = secrets.Server.Cache
	encoded.Security = secrets.Server.Security
	encoded.Page = secrets.Server.Pages
	encoded.Contact = secrets.Server.Contact
	encoded.SSL = secrets.Server.SSL
	encoded.Notify.Email.SMTP.Password = secrets.Notify.Email.SMTPPassword
	encoded.Server.Notifications = SecretNotificationsConfig{}
	encoded.Server.Cache = SecretCacheConfig{}
	encoded.Server.Security = SecretSecurityConfig{}
	encoded.Server.Pages = SecretPagesConfig{}
	encoded.Server.Contact = SecretServerContactConfig{}
	encoded.Server.SSL = SecretSSLConfig{}
	return encoded, nil
}

func (secrets *SecretsConfig) UnmarshalYAML(node *yaml.Node) error {
	var decoded secretsConfigYAML
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*secrets = SecretsConfig(decoded)
	secrets.Server.Database = secrets.Database
	secrets.Server.Cache = secrets.Database.Cache
	secrets.Server.Security = secrets.Security
	secrets.Server.Pages = secrets.Page
	secrets.Server.Contact = secrets.Contact
	secrets.Server.SSL = secrets.SSL
	secrets.Server.Notifications.Email.SMTP.Password = secrets.Notify.Email.SMTP.Password
	secrets.Notify.Email.SMTPPassword = secrets.Notify.Email.SMTP.Password
	return nil
}

type SecretNotifyConfig struct {
	Email SecretNotifyEmailConfig `yaml:"email"`
}

type SecretNotifyEmailConfig struct {
	SMTP         SecretSMTPConfig `yaml:"smtp"`
	SMTPPassword string           `yaml:"-"`
}

type SecretServerConfig struct {
	Token         string                    `yaml:"operator_token"`
	Database      SecretDatabaseConfig      `yaml:"-"`
	Cache         SecretCacheConfig         `yaml:"-"`
	Security      SecretSecurityConfig      `yaml:"-"`
	Pages         SecretPagesConfig         `yaml:"-"`
	Metrics       SecretMetricsConfig       `yaml:"-"`
	Logs          SecretLoggingConfig       `yaml:"-"`
	Notifications SecretNotificationsConfig `yaml:"-"`
	Contact       SecretServerContactConfig `yaml:"-"`
	SSL           SecretSSLConfig           `yaml:"-"`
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
	Webhooks map[string]string `yaml:"-"`
}

func (cfg *SecretContactRoleConfig) UnmarshalYAML(node *yaml.Node) error {
	var values map[string]yaml.Node
	if err := node.Decode(&values); err != nil {
		return err
	}
	decoded := SecretContactRoleConfig{Webhooks: make(map[string]string)}
	for key, value := range values {
		if !strings.HasPrefix(key, "webhooks_") {
			continue
		}
		var secret string
		if err := value.Decode(&secret); err != nil {
			return err
		}
		decoded.Webhooks[strings.TrimPrefix(key, "webhooks_")] = secret
	}
	*cfg = decoded
	return nil
}

func (cfg SecretContactRoleConfig) MarshalYAML() (any, error) {
	values := make(map[string]any, len(cfg.Webhooks))
	for key, secret := range cfg.Webhooks {
		values["webhooks_"+key] = secret
	}
	return values, nil
}

type SecretPagesConfig struct {
	Contact SecretContactPageConfig `yaml:"contact"`
}

type SecretContactPageConfig struct {
	Captcha          SecretContactCaptchaConfig `yaml:"captcha"`
	CaptchaSecretKey string                     `yaml:"-"`
}

type SecretContactCaptchaConfig struct {
	SecretKey string `yaml:"secret_key"`
}

func (cfg *SecretContactPageConfig) UnmarshalYAML(node *yaml.Node) error {
	var decoded struct {
		Captcha SecretContactCaptchaConfig `yaml:"captcha"`
	}
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*cfg = SecretContactPageConfig{Captcha: decoded.Captcha, CaptchaSecretKey: decoded.Captcha.SecretKey}
	return nil
}

func (cfg SecretContactPageConfig) MarshalYAML() (any, error) {
	captcha := cfg.Captcha
	if cfg.CaptchaSecretKey != "" {
		captcha.SecretKey = cfg.CaptchaSecretKey
	}
	return struct {
		Captcha SecretContactCaptchaConfig `yaml:"captcha"`
	}{Captcha: captcha}, nil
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
	Token string            `yaml:"token"`
	URL   string            `yaml:"url"`
	Cache SecretCacheConfig `yaml:"cache"`
}

type SecretCacheConfig struct {
	Password string `yaml:"password"`
	URL      string `yaml:"url"`
}

type SecretBackupConfig struct {
	Encryption SecretBackupEncryptionConfig `yaml:"encryption"`
}

type SecretBackupEncryptionConfig struct {
	Password string `yaml:"password"`
}

type SecretMetricsConfig struct {
	Auth SecretMetricsAuth `yaml:"auth"`
}

type SecretRootMetricsConfig struct {
	Prometheus SecretRootMetricsToken `yaml:"prometheus"`
	Grafana    SecretRootMetricsToken `yaml:"grafana"`
	Loki       SecretRootLokiMetrics  `yaml:"loki"`
}

type SecretRootMetricsToken struct {
	Token string `yaml:"token"`
}

type SecretRootLokiMetrics struct {
	PushToken   string               `yaml:"push_token"`
	StatusToken string               `yaml:"status_token"`
	Username    string               `yaml:"username"`
	Password    string               `yaml:"password"`
	Token       SecretRootLokiTokens `yaml:"-"`
}

func (cfg *SecretRootLokiMetrics) UnmarshalYAML(node *yaml.Node) error {
	var decoded struct {
		PushToken   string `yaml:"push_token"`
		StatusToken string `yaml:"status_token"`
		Username    string `yaml:"username"`
		Password    string `yaml:"password"`
	}
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*cfg = SecretRootLokiMetrics{
		PushToken:   decoded.PushToken,
		StatusToken: decoded.StatusToken,
		Username:    decoded.Username,
		Password:    decoded.Password,
		Token:       SecretRootLokiTokens{Push: decoded.PushToken, Pull: decoded.StatusToken},
	}
	return nil
}

func (cfg SecretRootLokiMetrics) MarshalYAML() (any, error) {
	pushToken := cfg.Token.Push
	if pushToken == "" {
		pushToken = cfg.PushToken
	}
	statusToken := cfg.Token.Pull
	if statusToken == "" {
		statusToken = cfg.StatusToken
	}
	return struct {
		PushToken   string `yaml:"push_token,omitempty"`
		StatusToken string `yaml:"status_token,omitempty"`
		Username    string `yaml:"username,omitempty"`
		Password    string `yaml:"password,omitempty"`
	}{PushToken: pushToken, StatusToken: statusToken, Username: cfg.Username, Password: cfg.Password}, nil
}

type SecretRootLokiTokens struct {
	Push string `yaml:"push"`
	Pull string `yaml:"pull"`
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
	CleanUnknownConfigFile(path, SecretsConfig{})
	return loadSecretsWithReader(path, os.ReadFile)
}

func loadSecretsWithReader(path string, readFile func(string) ([]byte, error)) (SecretsConfig, error) {
	var secrets SecretsConfig
	if err := secureSecretsPermissions(path, os.Chmod, projectpaths.WarnReadOnlyConfigPathOnce); err != nil {
		return secrets, err
	}
	data, err := readFile(path)
	if err == nil {
		if secrets, err = decodeSecretsConfig(data, path); err != nil {
			line := secretsParseErrorLine(data)
			log.Printf("ERROR: secrets.yml:%d is unparseable; secrets are unavailable", line)
			return SecretsConfig{Unavailable: true, ErrorLine: line}, nil
		}
	} else if !os.IsNotExist(err) {
		log.Printf("ERROR: could not read secrets file %s; secrets are unavailable: %v", path, err)
		return SecretsConfig{Unavailable: true}, nil
	}
	generated := false
	disclosure := ""
	if strings.TrimSpace(secrets.Server.Token) == "" {
		token, err := randomToken("adm_")
		if err != nil {
			return secrets, err
		}
		secrets.Server.Token = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "server.operator_token")
		disclosure = token
		generated = true
	} else if secrets.InvalidToken {
		log.Print("ERROR: invalid server.operator_token in secrets.yml; operator authentication is disabled")
	}
	if strings.TrimSpace(secrets.Server.Security.EncryptionKey) == "" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return secrets, fmt.Errorf("generate encryption key: %w", err)
		}
		secrets.Server.Security.EncryptionKey = hex.EncodeToString(key)
		secrets.Server.Security.EncryptionKeyVersion = 1
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "security.encryption_key")
		generated = true
	}
	if strings.TrimSpace(secrets.Notify.Email.SMTPPassword) == "" {
		secrets.Notify.Email.SMTPPassword = secrets.Server.Notifications.Email.SMTP.Password
	}
	secrets.Server.Notifications.Email.SMTP.Password = secrets.Notify.Email.SMTPPassword
	if strings.TrimSpace(secrets.Metrics.Prometheus.Token) == "" {
		secrets.Metrics.Prometheus.Token = secrets.Server.Metrics.Auth.Tokens.Prometheus
	}
	if strings.TrimSpace(secrets.Metrics.Grafana.Token) == "" {
		secrets.Metrics.Grafana.Token = secrets.Server.Metrics.Auth.Tokens.Grafana
	}
	if strings.TrimSpace(secrets.Metrics.Loki.Token.Pull) == "" {
		secrets.Metrics.Loki.Token.Pull = secrets.Server.Metrics.Auth.Tokens.Loki
	}
	if strings.TrimSpace(secrets.Metrics.Prometheus.Token) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Metrics.Prometheus.Token = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "metric.prometheus.token")
		generated = true
	}
	if strings.TrimSpace(secrets.Metrics.Grafana.Token) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Metrics.Grafana.Token = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "metric.grafana.token")
		generated = true
	}
	if strings.TrimSpace(secrets.Metrics.Loki.Token.Pull) == "" {
		token, err := randomToken("mtr_")
		if err != nil {
			return secrets, err
		}
		secrets.Metrics.Loki.Token.Pull = token
		secrets.GeneratedKeys = append(secrets.GeneratedKeys, "metric.loki.status_token")
		generated = true
	}
	secrets.Server.Metrics.Auth.Tokens.Prometheus = secrets.Metrics.Prometheus.Token
	secrets.Server.Metrics.Auth.Tokens.Grafana = secrets.Metrics.Grafana.Token
	secrets.Server.Metrics.Auth.Tokens.Loki = secrets.Metrics.Loki.Token.Pull
	secrets.Metrics.Loki.PushToken = secrets.Metrics.Loki.Token.Push
	secrets.Metrics.Loki.StatusToken = secrets.Metrics.Loki.Token.Pull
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
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return fmt.Errorf("resolve secrets file %s: %w", filepath.Base(path), err)
	}
	info, err := os.Stat(target)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect secrets file %s: %w", filepath.Base(path), err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("secrets path %s is not a regular file", filepath.Base(path))
	}
	if info.Mode().Perm() == 0o600 {
		return nil
	}
	if err := chmod(target, 0o600); err == nil {
		return nil
	} else if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("secrets file %s cannot be secured: %w", filepath.Base(path), err)
	}
	warn(path)
	return nil
}

func resolveSecretsTarget(path string) (string, error) {
	return projectpaths.ResolveAppFileTarget(path)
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
			secrets.GeneratedKeys = append(secrets.GeneratedKeys, "contact."+role.name+".webhooks_"+strings.TrimSuffix(key, "_secret"))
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
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return fmt.Errorf("resolve secrets.yml target: %w", err)
	}
	current, err := os.ReadFile(target)
	var data []byte
	if err == nil {
		if _, parseErr := decodeSecretsConfig(current, path); parseErr != nil {
			return fmt.Errorf("refuse to replace unparseable secrets.yml at line %d", secretsParseErrorLine(current))
		}
		data, err = mergeSecretsYAML(current, secrets)
		if err != nil {
			return fmt.Errorf("update secrets.yml values: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read existing secrets.yml before update: %w", err)
	} else {
		data, err = marshalYAMLIndent(secrets)
		if err != nil {
			return err
		}
	}
	data, err = removeDNSCredentialFilePaths(data)
	if err != nil {
		return fmt.Errorf("remove non-secret DNS key-file paths from secrets.yml: %w", err)
	}
	dir := filepath.Dir(target)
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
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func removeDNSCredentialFilePaths(data []byte) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("secrets document must be a YAML mapping")
	}
	current := document.Content[0]
	for _, name := range []string{"server", "ssl", "letsencrypt", "dns_credentials"} {
		if current.Kind != yaml.MappingNode {
			return data, nil
		}
		var next *yaml.Node
		for index := 0; index+1 < len(current.Content); index += 2 {
			if current.Content[index].Value == name {
				next = current.Content[index+1]
				break
			}
		}
		if next == nil {
			return data, nil
		}
		current = next
	}
	if current.Kind != yaml.MappingNode {
		return data, nil
	}
	removed := false
	for index := 0; index+1 < len(current.Content); {
		if current.Content[index].Value == "DNSUPDATE_TSIG_FILE" || current.Content[index].Value == "RFC2136_TSIG_FILE" {
			current.Content = append(current.Content[:index], current.Content[index+2:]...)
			removed = true
			continue
		}
		index += 2
	}
	if !removed {
		return data, nil
	}
	return marshalYAMLIndent(&document)
}

func mergeSecretsYAML(current []byte, secrets SecretsConfig) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(current, &document); err != nil {
		return nil, err
	}
	updatedData, err := yaml.Marshal(secrets)
	if err != nil {
		return nil, err
	}
	var updated yaml.Node
	if err := yaml.Unmarshal(updatedData, &updated); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode || len(updated.Content) != 1 || updated.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("secrets document must be a YAML mapping")
	}
	if err := mergeSecretsYAMLMapping(document.Content[0], updated.Content[0]); err != nil {
		return nil, err
	}
	return marshalYAMLIndent(&document)
}

func mergeSecretsYAMLMapping(current, updated *yaml.Node) error {
	if current.Kind != yaml.MappingNode || updated.Kind != yaml.MappingNode {
		return errors.New("secrets mapping has an invalid YAML node")
	}
	indices := make(map[string]int, len(current.Content)/2)
	for index := 0; index+1 < len(current.Content); index += 2 {
		indices[current.Content[index].Value] = index
	}
	for index := 0; index+1 < len(updated.Content); index += 2 {
		key, value := updated.Content[index], updated.Content[index+1]
		currentIndex, exists := indices[key.Value]
		if !exists {
			current.Content = append(current.Content, key, value)
			continue
		}
		currentValue := current.Content[currentIndex+1]
		if currentValue.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			if err := mergeSecretsYAMLMapping(currentValue, value); err != nil {
				return err
			}
			continue
		}
		replacement := *value
		replacement.HeadComment = currentValue.HeadComment
		replacement.LineComment = currentValue.LineComment
		replacement.FootComment = currentValue.FootComment
		current.Content[currentIndex+1] = &replacement
	}
	return nil
}

// RotateAtRestEncryptionKey atomically replaces the at-rest key and re-encrypts
// the DNS provider credentials stored beside it.
func RotateAtRestEncryptionKey(path string, key []byte) (map[string]string, error) {
	secrets, credentials, err := atRestSecretsWithKey(path, key)
	if err != nil {
		return nil, err
	}
	if err := writeSecretsAtomic(path, secrets); err != nil {
		return nil, fmt.Errorf("write rotated secrets atomically: %w", err)
	}
	return credentials, nil
}

// StageAtRestEncryptionKey writes the complete rotated secrets file to path.new.
func StageAtRestEncryptionKey(path string, key []byte) (map[string]string, error) {
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return nil, fmt.Errorf("resolve secrets.yml target: %w", err)
	}
	stagedPath := target + ".new"
	if _, err := os.Lstat(stagedPath); err == nil {
		return nil, fmt.Errorf("staged secrets file already exists")
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect staged secrets file: %w", err)
	}
	secrets, credentials, err := atRestSecretsWithKey(path, key)
	if err != nil {
		return nil, err
	}
	if err := writeSecretsAtomic(stagedPath, secrets); err != nil {
		return nil, fmt.Errorf("write staged secrets atomically: %w", err)
	}
	return credentials, nil
}

// LoadStagedAtRestEncryptionKey reads the key and credentials from path.new.
func LoadStagedAtRestEncryptionKey(path string) ([]byte, map[string]string, bool, error) {
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("resolve secrets.yml target: %w", err)
	}
	stagedPath := target + ".new"
	if err := secureSecretsPermissions(stagedPath, os.Chmod, projectpaths.WarnReadOnlyConfigPathOnce); err != nil {
		return nil, nil, false, fmt.Errorf("secure staged secrets file: %w", err)
	}
	info, err := os.Lstat(stagedPath)
	if os.IsNotExist(err) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("inspect staged secrets file: %w", err)
	}
	if !stagedSecretsFileIsPrivate(info.Mode()) {
		return nil, nil, false, fmt.Errorf("staged secrets file must be a regular file with mode 0600")
	}
	data, err := os.ReadFile(stagedPath)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read staged secrets file: %w", err)
	}
	secrets, err := decodeSecretsConfig(data, stagedPath)
	if err != nil {
		return nil, nil, false, fmt.Errorf("parse staged secrets file: %w", err)
	}
	key, err := hex.DecodeString(secrets.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		return nil, nil, false, fmt.Errorf("staged at-rest encryption key is invalid")
	}
	return key, secrets.Server.SSL.LetsEncrypt.DNSCredentials, true, nil
}

func stagedSecretsFileIsPrivate(mode os.FileMode) bool {
	return mode.IsRegular() && mode.Perm() == 0o600
}

// RemoveStagedAtRestEncryptionKey removes a redundant staged file after recovery.
func RemoveStagedAtRestEncryptionKey(path string) error {
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return fmt.Errorf("resolve secrets.yml target: %w", err)
	}
	if err := os.Remove(target + ".new"); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove staged secrets file: %w", err)
	}
	directory, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

// ActivateStagedAtRestEncryptionKey atomically promotes path.new to path.
func ActivateStagedAtRestEncryptionKey(path string) error {
	target, err := resolveSecretsTarget(path)
	if err != nil {
		return fmt.Errorf("resolve secrets.yml target: %w", err)
	}
	stagedPath := target + ".new"
	staged, err := loadSecrets(stagedPath)
	if err != nil {
		return fmt.Errorf("load staged secrets for activation: %w", err)
	}
	if staged.Unavailable {
		return fmt.Errorf("staged secrets.yml is unparseable at line %d", staged.ErrorLine)
	}
	key, err := hex.DecodeString(staged.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		return fmt.Errorf("staged at-rest encryption key is invalid")
	}
	if err := os.Rename(stagedPath, target); err != nil {
		return fmt.Errorf("activate staged secrets file: %w", err)
	}
	directory, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func atRestSecretsWithKey(path string, key []byte) (SecretsConfig, map[string]string, error) {
	if len(key) != 32 {
		return SecretsConfig{}, nil, fmt.Errorf("at-rest encryption key must be 32 bytes")
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		return SecretsConfig{}, nil, fmt.Errorf("load secrets for key rotation: %w", err)
	}
	if secrets.Unavailable {
		return SecretsConfig{}, nil, fmt.Errorf("load secrets for key rotation: secrets.yml is unparseable at line %d", secrets.ErrorLine)
	}
	credentials := secrets.Server.SSL.LetsEncrypt.DNSCredentials
	if len(credentials) > 0 {
		oldKey, decodeErr := hex.DecodeString(secrets.Server.Security.EncryptionKey)
		if decodeErr != nil {
			return SecretsConfig{}, nil, fmt.Errorf("decode previous at-rest key for DNS credential rotation")
		}
		rotated, rotateErr := ssl.ReencryptCredentials(credentials, oldKey, key)
		if rotateErr != nil {
			return SecretsConfig{}, nil, fmt.Errorf("re-encrypt DNS provider credentials: %w", rotateErr)
		}
		credentials = rotated
		secrets.Server.SSL.LetsEncrypt.DNSCredentials = rotated
	}
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(key)
	secrets.Server.Security.EncryptionKeyVersion++
	if secrets.Server.Security.EncryptionKeyVersion < 1 {
		secrets.Server.Security.EncryptionKeyVersion = 1
	}
	return secrets, credentials, nil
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
