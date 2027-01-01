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
	tokens := []string{secrets.Metrics.Prometheus.Token, secrets.Metrics.Grafana.Token, secrets.Metrics.Loki.Token.Pull}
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
	values, err := decodeYAMLMap(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"metric", "prometheus", "token"}, {"metric", "grafana", "token"}, {"metric", "loki", "status_token"}} {
		if value, ok := getPath(values, path); !ok || value == "" {
			t.Errorf("secrets YAML is missing canonical key %v", path)
		}
	}
	reloaded, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Metrics != secrets.Metrics {
		t.Fatal("metrics service tokens changed after reload")
	}
}

func TestLoadSecretsKeepsSymlinkAndWritesResolvedTarget(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()
	path := filepath.Join(configDir, "secrets.yml")
	target := filepath.Join(targetDir, "secrets.yml")
	if err := os.WriteFile(target, []byte("server:\n  operator_token: adm_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(path)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("secrets path info = %v, error = %v; want original symlink", linkInfo, err)
	}
	linkTarget, err := os.Readlink(path)
	if err != nil || linkTarget != target {
		t.Fatalf("secrets symlink target = %q, error = %v; want %q", linkTarget, err, target)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("resolved secrets target mode = %v, error = %v; want 0600", info, err)
	}
	loaded, err := loadSecrets(path)
	if err != nil || loaded.Server.Token != secrets.Server.Token {
		t.Fatalf("secrets reloaded through symlink = %q, error = %v", loaded.Server.Token, err)
	}
}

func TestLoadSecretsCreatesDanglingSymlinkTarget(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()
	path := filepath.Join(configDir, "secrets.yml")
	target := filepath.Join(targetDir, "secrets.yml")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	if _, err := loadSecrets(path); err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(path)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("secrets path info = %v, error = %v; want original dangling symlink", linkInfo, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("created secrets target mode = %v, error = %v; want 0600", info, err)
	}
}

func TestLoadFileKeepsSecretsSymlinkAndWritesResolvedTarget(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()
	linkPath := filepath.Join(configDir, "secrets.yml")
	targetPath := filepath.Join(targetDir, "secrets.yml")
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	if _, err := LoadFile(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(linkPath)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("secrets path info = %v, error = %v; want original symlink", linkInfo, err)
	}
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatalf("resolved secrets target was not created: %v", err)
	}
}

func TestAtRestKeyRotationKeepsSecretsSymlink(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()
	path := filepath.Join(configDir, "secrets.yml")
	target := filepath.Join(targetDir, "secrets.yml")
	if err := os.WriteFile(target, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(oldKey)
	if err := writeSecretsAtomic(path, secrets); err != nil {
		t.Fatal(err)
	}
	if _, err := StageAtRestEncryptionKey(path, newKey); err != nil {
		t.Fatal(err)
	}
	stagedTarget := target + ".new"
	if _, err := os.Stat(stagedTarget); err != nil {
		t.Fatalf("staged secrets target is missing: %v", err)
	}
	if _, err := os.Lstat(path + ".new"); !os.IsNotExist(err) {
		t.Fatalf("staged secrets were written beside the symlink: %v", err)
	}
	if err := ActivateStagedAtRestEncryptionKey(path); err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(path)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("secrets path info after key rotation = %v, error = %v; want original symlink", linkInfo, err)
	}
	active, err := loadSecrets(path)
	if err != nil || active.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatalf("active key after symlink rotation = %q, error = %v", active.Server.Security.EncryptionKey, err)
	}
}

func TestLoadSecretsUnparseableFileFailsClosedWithoutReplacingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server:\n  operator_token: [sensitive-not-logged\n"), 0o600); err != nil {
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
	contents := []byte("server:\n  operator_token: adm_invalid\n")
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
	if !strings.Contains(output.String(), "ERROR: invalid server.operator_token in secrets.yml") || strings.Contains(output.String(), "adm_invalid") {
		t.Fatalf("invalid-token error is missing or disclosed its value: %s", output.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(actual, []byte("operator_token: adm_invalid")) {
		t.Fatalf("invalid token was replaced in secrets.yml: %s", actual)
	}
}

func TestGeneratedSecretsRemoveUnknownKeysAndPreserveCommentsAndBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := []byte("# operator-owned secret notes\nserver:\n  operator_note: keep-this-setting # keep this comment\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if secrets.Unavailable || !ValidOperatorToken(secrets.Server.Token) {
		t.Fatalf("generated secrets state = unavailable:%t token-valid:%t", secrets.Unavailable, ValidOperatorToken(secrets.Server.Token))
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(actual, []byte("operator_note")) {
		t.Fatalf("unknown secret key remains after cleanup: %s", actual)
	}
	for _, expected := range [][]byte{
		[]byte("# operator-owned secret notes"),
		[]byte("# keep this comment"),
	} {
		if !bytes.Contains(actual, expected) {
			t.Fatalf("generated secrets removed comment %q from secrets.yml: %s", expected, actual)
		}
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backup, contents) {
		t.Fatal("secrets backup is not a byte-for-byte copy of the original file")
	}
}

func TestLoadFileKeepsMalformedSecretsUnavailableWithoutScrubbingConfig(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	configContents := []byte("server:\n  port: \"8080\"\ndb:\n  url: \"libsql://operator:private-value@db.example.test\"\n")
	writeConfigTestFile(t, serverPath, string(configContents))
	secretsPath := filepath.Join(directory, "secrets.yml")
	secretsContents := []byte("server:\n  operator_token: [private-value\n")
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
	if !bytes.Contains(actualConfig, []byte(`port: "8080"`)) || !bytes.Contains(actualConfig, []byte("libsql://operator:private-value@db.example.test")) {
		t.Fatalf("configuration values were scrubbed while secrets were unreadable: %q", actualConfig)
	}
	values, err := decodeYAMLMap(actualConfig)
	if err != nil {
		t.Fatalf("decode config after schedule persistence: %v", err)
	}
	for _, definition := range randomizedScheduleDefaults {
		stored, exists := getPath(values, []string{"scheduler", definition.task, "schedule"})
		if !exists || stored != cfg.Server.Scheduler.Tasks[definition.task].Schedule {
			t.Fatalf("%s schedule was not persisted without changing secret state: stored=%#v runtime=%q", definition.task, stored, cfg.Server.Scheduler.Tasks[definition.task].Schedule)
		}
	}
	actualSecrets, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actualSecrets, secretsContents) {
		t.Fatalf("unparseable secrets file changed: %q", actualSecrets)
	}
}

func TestLoadSecretsKeepsUnreadableFileUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := []byte("server:\n  operator_token: adm_0123456789abcdefghijklmnopqrstuv\n")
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

	secrets, err := loadSecretsWithReader(path, func(string) ([]byte, error) {
		return nil, os.ErrPermission
	})
	if err != nil {
		t.Fatalf("loadSecretsWithReader() returned an error for an unreadable secrets file: %v", err)
	}
	if !secrets.Unavailable || secrets.Server.Token != "" || secrets.Server.Security.EncryptionKey != "" {
		t.Fatalf("unreadable secrets state generated or exposed values: %+v", secrets)
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, contents) {
		t.Fatalf("unreadable secrets file changed: %q", actual)
	}
	if got := strings.Count(output.String(), "ERROR: could not read secrets file "+path+"; secrets are unavailable:"); got != 1 {
		t.Fatalf("unreadable secrets error count = %d, want one; log: %s", got, output.String())
	}
}

func TestLoadFileRejectsDirectoryAtMainConfigPath(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	if err := os.Mkdir(serverPath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(serverPath, 0o700); err != nil && !os.IsNotExist(err) {
			t.Errorf("restore unreadable config fixture permissions: %v", err)
		}
	})
	dropInDirectory := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDirectory, "10-server.yml")
	if err := os.WriteFile(dropInPath, []byte("server:\n  port: \"64750\"\n"), 0o600); err != nil {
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

	if _, err := LoadFile(serverPath); err == nil {
		t.Fatal("LoadFile() accepted a directory at the server.yml path")
	}
}

func TestLoadSecretsInvalidValueFallsBackPerKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := "server:\n  operator_token: adm_0123456789abcdefghijklmnopqrstuv\nmetric:\n  prometheus:\n    token: 123456\n"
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
	if !strings.HasPrefix(secrets.Metrics.Prometheus.Token, "mtr_") {
		t.Fatalf("invalid metrics token was not reset and generated: %q", secrets.Metrics.Prometheus.Token)
	}
	warning := output.String()
	if !strings.Contains(warning, "secrets.yml:5: metric.prometheus.token") {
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

func TestSecureSecretsPermissionsRejectsUnsecurableReadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	err := secureSecretsPermissions(path, func(string, os.FileMode) error {
		return errors.New("read-only mount")
	}, func(string) {
		t.Fatal("unsecurable group/world-readable secrets file was accepted")
	})
	if err == nil {
		t.Fatal("unsecurable group/world-readable secrets file was accepted")
	}
}

func TestReadSecretsReadOnlyRejectsUnsecurableWritableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server:\n  operator_token: leaked-if-read\n"), 0o660); err != nil {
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

func TestStageAtRestEncryptionKeyActivatesOnlyAfterExplicitPromotion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	secrets, err := loadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	secrets.Server.Security.EncryptionKey = hex.EncodeToString(oldKey)
	if err := writeSecretsAtomic(path, secrets); err != nil {
		t.Fatal(err)
	}
	if _, err := StageAtRestEncryptionKey(path, newKey); err != nil {
		t.Fatal(err)
	}
	active, err := loadSecrets(path)
	if err != nil || active.Server.Security.EncryptionKey != hex.EncodeToString(oldKey) {
		t.Fatalf("staging changed active key: key=%q err=%v", active.Server.Security.EncryptionKey, err)
	}
	stagedPath := path + ".new"
	info, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("staged secrets mode = %v; want 0600", info.Mode().Perm())
	}
	staged, err := loadSecrets(stagedPath)
	if err != nil || staged.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatalf("staged key = %q, err=%v", staged.Server.Security.EncryptionKey, err)
	}
	if err := ActivateStagedAtRestEncryptionKey(path); err != nil {
		t.Fatal(err)
	}
	active, err = loadSecrets(path)
	if err != nil || active.Server.Security.EncryptionKey != hex.EncodeToString(newKey) {
		t.Fatalf("activated key = %q, err=%v", active.Server.Security.EncryptionKey, err)
	}
	if _, err := os.Stat(stagedPath); !os.IsNotExist(err) {
		t.Fatalf("staged file remains after activation: %v", err)
	}
}

func TestStageAtRestEncryptionKeyRefusesExistingStage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", []byte("staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StageAtRestEncryptionKey(path, []byte("abcdef0123456789abcdef0123456789")); err == nil {
		t.Fatal("staging overwrote an existing recovery file")
	}
}

func TestStagedSecretsFileRequiresRegularPrivateMode(t *testing.T) {
	if !stagedSecretsFileIsPrivate(0o600) {
		t.Fatal("regular staged file with mode 0600 was rejected")
	}
	for _, mode := range []os.FileMode{0o400, 0o640, 0o644, os.ModeDir | 0o600, os.ModeSymlink | 0o600} {
		if stagedSecretsFileIsPrivate(mode) {
			t.Errorf("staged file mode %v was accepted", mode)
		}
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

func TestRotateAtRestEncryptionKeyPreservesUnparseableSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yml")
	contents := []byte("server:\n  operator_token: [operator-value\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateAtRestEncryptionKey(path, []byte("abcdef0123456789abcdef0123456789")); err == nil || !strings.Contains(err.Error(), "unparseable") {
		t.Fatalf("rotation error = %v, want an unparseable secrets error", err)
	}
	if err := writeSecretsAtomic(path, SecretsConfig{}); err == nil || !strings.Contains(err.Error(), "unparseable") {
		t.Fatalf("direct write error = %v, want an unparseable secrets error", err)
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, contents) {
		t.Fatalf("failed rotation changed unparseable secrets.yml: %q", actual)
	}
}
