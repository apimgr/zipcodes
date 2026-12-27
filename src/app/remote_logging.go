package app

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/server/metrics"
)

func remoteLoggingConfig(cfg *config.ServerConfig, configDir string) logging.RemoteConfig {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	remote := cfg.Server.Logs.Remote
	lokiSecrets := cfg.Secrets.Server.Logs.Remote.Loki.Auth
	pushToken := firstSecret(cfg.Secrets.Metrics.Loki.Token.Push, lokiSecrets.BearerToken)
	username := firstSecret(cfg.Secrets.Metrics.Loki.Username, lokiSecrets.Username)
	password := firstSecret(cfg.Secrets.Metrics.Loki.Password, lokiSecrets.Password)
	authType := remote.Loki.Auth.Type
	if pushToken != "" {
		authType = "bearer"
	} else if username != "" || password != "" {
		authType = "basic"
	}
	loki := logging.LokiConfig{
		Enabled: remote.Loki.Enabled, PushURL: remote.Loki.PushURL, TenantID: remote.Loki.TenantID,
		IncludeDebug: remote.Loki.Debug, Environment: remote.Loki.Environment,
		AuthType: authType, BearerToken: firstSecret(pushToken, remote.Loki.Auth.BearerToken),
		Username: firstSecret(username, remote.Loki.Auth.Username), Password: firstSecret(password, remote.Loki.Auth.Password),
		Labels: remote.Loki.Labels, BatchSize: remote.Loki.BatchSize, QueueCapacity: remote.Loki.QueueCapacity,
		FlushInterval: parseRemoteDuration(remote.Loki.FlushInterval, time.Second), RequestTimeout: 10 * time.Second,
	}
	syslog := logging.SyslogConfig{
		Enabled: remote.Syslog.Enabled, Address: remote.Syslog.Address, Transport: remote.Syslog.Transport,
		ForwardDebug: remote.Syslog.ForwardDebug,
		AppName:      remote.Syslog.AppName, Facility: remote.Syslog.Facility, QueueCapacity: remote.Syslog.QueueCapacity,
		RequestTimeout: 5 * time.Second,
	}
	if syslog.Enabled && strings.EqualFold(syslog.Transport, "tls") {
		resolved, err := resolveSyslogTLSFiles(filepath.Join(configDir, "ssl"), config.RemoteSyslogTLSConfig{
			VerifyPeer: remote.Syslog.TLSVerifyPeer, CAFile: remote.Syslog.TLSCAFile,
			ClientCertFile: remote.Syslog.TLSClientCert, ClientKeyFile: remote.Syslog.TLSClientKey,
		})
		if err != nil {
			log.Printf("WARN remote syslog disabled because TLS files are invalid: %v", err)
			syslog.Enabled = false
		} else {
			syslog.TLS = logging.SyslogTLSConfig{
				VerifyPeer: resolved.VerifyPeer, VerifyPeerSet: true, CAFile: resolved.CAFile,
				ClientCertFile: resolved.ClientCertFile, ClientKeyFile: resolved.ClientKeyFile,
			}
		}
	}
	return logging.RemoteConfig{
		QueueCapacity: 10000, ShutdownTimeout: 5 * time.Second,
		Secrets: collectConfiguredSecrets(reflect.ValueOf(cfg.Secrets)),
		OnDrop: func(sink, kind string, count uint64) {
			metrics.LogSinkDropped.WithLabelValues(sink, kind).Add(float64(count))
		},
		Loki: loki, Syslog: syslog,
	}
}

func parseRemoteDuration(value string, fallback time.Duration) time.Duration {
	parsed, err := time.ParseDuration(strings.TrimSpace(value))
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func firstSecret(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func collectConfiguredSecrets(value reflect.Value) []string {
	seen := make(map[string]struct{})
	var secrets []string
	var visit func(reflect.Value)
	visit = func(current reflect.Value) {
		if !current.IsValid() {
			return
		}
		for current.Kind() == reflect.Interface || current.Kind() == reflect.Pointer {
			if current.IsNil() {
				return
			}
			current = current.Elem()
		}
		switch current.Kind() {
		case reflect.String:
			secret := current.String()
			if secret != "" {
				if _, exists := seen[secret]; !exists {
					seen[secret] = struct{}{}
					secrets = append(secrets, secret)
				}
			}
		case reflect.Struct:
			for index := 0; index < current.NumField(); index++ {
				if current.Type().Field(index).Name != "GeneratedKeys" {
					visit(current.Field(index))
				}
			}
		case reflect.Map:
			iterator := current.MapRange()
			for iterator.Next() {
				visit(iterator.Value())
			}
		case reflect.Slice, reflect.Array:
			for index := 0; index < current.Len(); index++ {
				visit(current.Index(index))
			}
		}
	}
	visit(value)
	sort.Strings(secrets)
	return secrets
}

func resolveSyslogTLSFiles(sslDirectory string, settings config.RemoteSyslogTLSConfig) (config.RemoteSyslogTLSConfig, error) {
	originalRoot, absoluteErr := filepath.Abs(sslDirectory)
	root, err := paths.ResolveAppFileTarget(sslDirectory)
	if err != nil || absoluteErr != nil {
		return settings, errors.New("syslog TLS directory is unavailable")
	}
	if filepath.Clean(originalRoot) != filepath.Clean(root) {
		log.Printf("INFO: resolved app path %s -> %s", originalRoot, root)
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return settings, errors.New("syslog TLS directory is unavailable")
	}
	resolve := func(name, value string, privateKey bool) (string, error) {
		value = strings.TrimSpace(value)
		if value == "" {
			return "", nil
		}
		if filepath.IsAbs(value) || filepath.Clean(value) != value || value == "." || value == ".." || strings.HasPrefix(value, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("%s must name a file inside config_dir/ssl", name)
		}
		path := filepath.Join(root, value)
		resolved, err := paths.ResolveAppFileTarget(path)
		if err != nil {
			return "", fmt.Errorf("%s must name a regular file inside config_dir/ssl", name)
		}
		if filepath.Clean(path) != filepath.Clean(resolved) {
			log.Printf("INFO: resolved app path %s -> %s", path, resolved)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s must name a regular file inside config_dir/ssl", name)
		}
		if privateKey && info.Mode().Perm() != 0o600 {
			return "", fmt.Errorf("%s must have mode 0600", name)
		}
		return resolved, nil
	}
	var resolveErr error
	if settings.CAFile, resolveErr = resolve("syslog tls ca_file", settings.CAFile, false); resolveErr != nil {
		return settings, resolveErr
	}
	if settings.ClientCertFile, resolveErr = resolve("syslog tls client_cert_file", settings.ClientCertFile, false); resolveErr != nil {
		return settings, resolveErr
	}
	if settings.ClientKeyFile, resolveErr = resolve("syslog tls client_key_file", settings.ClientKeyFile, true); resolveErr != nil {
		return settings, resolveErr
	}
	if (settings.ClientCertFile == "") != (settings.ClientKeyFile == "") {
		return settings, errors.New("syslog TLS client certificate and key must be configured together")
	}
	return settings, nil
}
