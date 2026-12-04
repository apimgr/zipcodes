package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/ssl"
)

func TestLoadSecretsGeneratesIndependentMetricsTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	tokens := []string{secrets.Server.Metrics.Auth.Tokens.Prometheus, secrets.Server.Metrics.Auth.Tokens.Grafana, secrets.Server.Metrics.Auth.Tokens.Loki}
	seen := make(map[string]bool, len(tokens))
	for _, token := range tokens {
		if len(token) != len("mtr_")+32 || token[:4] != "mtr_" || seen[token] {
			t.Fatalf("invalid or repeated metrics token: %q", token)
		}
		seen[token] = true
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode = %04o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"\n  metrics:\n", "\n    auth:\n", "\n      tokens:\n", "\n        prometheus:"} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("secrets YAML is missing canonical two-space nesting %q", expected)
		}
	}
	reloaded, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Server.Metrics.Auth.Tokens != secrets.Server.Metrics.Auth.Tokens {
		t.Fatal("metrics service tokens changed after reload")
	}
}

func TestLoadSecretsUnparseableFileFailsClosedWithoutReplacingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server:\n  token: [sensitive-not-logged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if !secrets.Unavailable || secrets.ErrorLine < 1 {
		t.Fatalf("unparseable secrets state = unavailable:%t line:%d", secrets.Unavailable, secrets.ErrorLine)
	}
	if secrets.Server.Token != "" || len(secrets.GeneratedKeys) != 0 {
		t.Fatalf("unparseable secrets generated values: %+v", secrets)
	}
	if !strings.Contains(output.String(), "ERROR: secrets.yml:") || !strings.Contains(output.String(), "is unparseable; secrets are unavailable") {
		t.Fatalf("missing safe unparseable secrets error: %s", output.String())
	}
	if strings.Contains(output.String(), "sensitive-not-logged") {
		t.Fatalf("parse warning exposed invalid secret content: %s", output.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, original) {
		t.Fatalf("unparseable secrets file changed: %q", actual)
	}
}

func TestLoadSecretsPreservesInvalidOperatorToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := []byte("server:\n  token: adm_invalid\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if !secrets.InvalidToken || secrets.Server.Token != "adm_invalid" {
		t.Fatalf("invalid operator token was not preserved: %+v", secrets)
	}
	if !strings.Contains(output.String(), "ERROR: invalid server.token in secrets.yml") || strings.Contains(output.String(), "adm_invalid") {
		t.Fatalf("invalid-token error is missing or disclosed its value: %s", output.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(actual, []byte("token: adm_invalid")) {
		t.Fatalf("invalid token was replaced in secrets.yml: %s", actual)
	}
}

func TestLoadFileKeepsMalformedSecretsUnavailableWithoutScrubbingConfig(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	configContents := []byte("server:\n  port: \"8080\"\n  database:\n    url: \"libsql://operator:private-value@db.example.test\"\n")
	if err := os.WriteFile(serverPath, configContents, 0o600); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(directory, "secrets.yml")
	secretsContents := []byte("server:\n  token: [private-value\n")
	if err := os.WriteFile(secretsPath, secretsContents, 0o600); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	previousConfig, previousPath := current, configPath
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		current, configPath = previousConfig, previousPath
		mu.Unlock()
	})

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Secrets.Unavailable || cfg.Secrets.ErrorLine < 1 {
		t.Fatalf("loaded secret availability = unavailable:%t line:%d", cfg.Secrets.Unavailable, cfg.Secrets.ErrorLine)
	}
	if !cfg.Runtime.ConfigurationDegraded {
		t.Fatal("unreadable secrets did not degrade configuration health")
	}
	actualConfig, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actualConfig, configContents) {
		t.Fatalf("configuration changed while secrets were unreadable: %q", actualConfig)
	}
	actualSecrets, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actualSecrets, secretsContents) {
		t.Fatalf("unparseable secrets file changed: %q", actualSecrets)
	}
}

func TestLoadSecretsInvalidValueFallsBackPerKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := "server:\n  token: adm_0123456789abcdefghijklmnopqrstuv\n  metrics:\n    auth:\n      tokens:\n        prometheus: 123456\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if secrets.Server.Token != "adm_0123456789abcdefghijklmnopqrstuv" {
		t.Fatalf("valid token was discarded with another invalid key: %q", secrets.Server.Token)
	}
	if !strings.HasPrefix(secrets.Server.Metrics.Auth.Tokens.Prometheus, "mtr_") {
		t.Fatalf("invalid metrics token was not reset and generated: %q", secrets.Server.Metrics.Auth.Tokens.Prometheus)
	}
	warning := output.String()
	if !strings.Contains(warning, "secrets.yml:6: server.metrics.auth.tokens.prometheus") {
		t.Fatalf("invalid secret warning lacks source provenance: %s", warning)
	}
	if strings.Contains(warning, "123456") {
		t.Fatalf("invalid secret warning disclosed the value: %s", warning)
	}
}

func TestSecureSecretsPermissionsAllowsReadOnlyNonWritableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	var warned string
	err := secureSecretsPermissions(path, func(string, os.FileMode) error {
		return errors.New("read-only mount")
	}, func(value string) {
		warned = value
	})
	if err != nil {
		t.Fatalf("secure read-only secrets file: %v", err)
	}
	if warned != path {
		t.Fatalf("read-only warning path = %q, want %q", warned, path)
	}
}

func TestSecureSecretsPermissionsRejectsUnsecurableWritableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	err := secureSecretsPermissions(path, func(string, os.FileMode) error {
		return errors.New("read-only mount")
	}, func(string) {
		t.Fatal("unsecurable writable secrets file was accepted")
	})
	if err == nil {
		t.Fatal("unsecurable group-writable secrets file was accepted")
	}
}

func TestReadSecretsReadOnlyRejectsUnsecurableWritableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server:\n  token: leaked-if-read\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	secrets, err := readSecretsReadOnly(path, func(string, os.FileMode) error {
		return errors.New("read-only mount")
	}, func(string) {
		t.Fatal("unsecurable writable secrets file was accepted")
	})
	if err == nil {
		t.Fatal("unsecurable writable secrets file was read")
	}
	if secrets.Server.Token != "" {
		t.Fatal("secrets were returned after permission failure")
	}
}

func TestRotateAtRestEncryptionKeyReencryptsDNSCredentialsAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	ciphertext, err := ssl.EncryptCredential(oldKey, "dns-provider-secret")
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(oldKey)
	secrets.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"CF_DNS_API_TOKEN": ciphertext}
	if err := writeSecretsAtomic(path, secrets); err != nil {
		t.Fatal(err)
	}

	rotated, err := RotateAtRestEncryptionKey(path, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(rotated) != 1 {
		t.Fatalf("rotated credential count = %d, want 1", len(rotated))
	}
	plaintext, err := ssl.DecryptCredential(newKey, rotated["CF_DNS_API_TOKEN"])
	if err != nil || plaintext != "dns-provider-secret" {
		t.Fatalf("credential under new key = %q, %v", plaintext, err)
	}
	if _, err := ssl.DecryptCredential(oldKey, rotated["CF_DNS_API_TOKEN"]); err == nil {
		t.Fatal("rotated DNS credential still decrypts with the previous key")
	}
	secrets, err = loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if secrets.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatal("new encryption key was not persisted with the DNS credential")
	}
	if got := secrets.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]; got != rotated["CF_DNS_API_TOKEN"] {
		t.Fatal("persisted DNS credential differs from the returned rotated value")
	}
}

func TestRotateAtRestEncryptionKeyPreservesSecretsOnDNSDecryptFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	wrongKey := []byte("0123456789abcdef0123456789abcdef")
	actualKey := []byte("abcdef0123456789abcdef0123456789")
	newKey := []byte("fedcba9876543210fedcba9876543210")
	ciphertext, err := ssl.EncryptCredential(actualKey, "dns-provider-secret")
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(wrongKey)
	secrets.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"CF_DNS_API_TOKEN": ciphertext}
	if err := writeSecretsAtomic(path, secrets); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RotateAtRestEncryptionKey(path, newKey); err == nil {
		t.Fatal("accepted a DNS credential encrypted under an unknown key")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("failed key rotation changed secrets.yml")
	}
}
