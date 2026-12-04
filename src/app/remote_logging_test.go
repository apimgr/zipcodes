package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestResolveSyslogTLSFilesConfinesFilesAndRequiresPrivateKeyMode(t *testing.T) {
	root := t.TempDir()
	sslDirectory := filepath.Join(root, "ssl")
	if err := os.Mkdir(sslDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"ca.pem": 0o644, "client.pem": 0o644, "client.key": 0o600} {
		if err := os.WriteFile(filepath.Join(sslDirectory, name), []byte("fixture"), mode); err != nil {
			t.Fatal(err)
		}
	}
	settings := config.RemoteSyslogTLSConfig{VerifyPeer: true, CAFile: "ca.pem", ClientCertFile: "client.pem", ClientKeyFile: "client.key"}
	resolved, err := resolveSyslogTLSFiles(sslDirectory, settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{resolved.CAFile, resolved.ClientCertFile, resolved.ClientKeyFile} {
		relative, err := filepath.Rel(sslDirectory, path)
		if err != nil || relative == ".." || filepath.IsAbs(relative) {
			t.Fatalf("resolved TLS path escaped SSL directory: %q (%v)", path, err)
		}
	}
	if _, err := resolveSyslogTLSFiles(sslDirectory, config.RemoteSyslogTLSConfig{ClientKeyFile: "client.pem"}); err == nil {
		t.Fatal("accepted a syslog client key without mode 0600")
	}
	if _, err := resolveSyslogTLSFiles(sslDirectory, config.RemoteSyslogTLSConfig{CAFile: "../outside.pem"}); err == nil {
		t.Fatal("accepted a syslog CA path outside config_dir/ssl")
	}
	if _, err := resolveSyslogTLSFiles(sslDirectory, config.RemoteSyslogTLSConfig{ClientCertFile: "client.pem"}); err == nil {
		t.Fatal("accepted a client certificate without a key")
	}
}

func TestResolveSyslogTLSFilesRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	sslDirectory := filepath.Join(root, "ssl")
	if err := os.Mkdir(sslDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside.pem")
	if err := os.WriteFile(target, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(sslDirectory, "linked.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSyslogTLSFiles(sslDirectory, config.RemoteSyslogTLSConfig{CAFile: "linked.pem"}); err == nil {
		t.Fatal("accepted a symlinked syslog CA file")
	}
}

func TestRemoteLoggingConfigUsesSecretStoreAndRedactsAllSecrets(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Logs.Remote.Loki.Enabled = true
	cfg.Server.Logs.Remote.Loki.PushURL = "https://logs.example.test/loki/api/v1/push"
	cfg.Server.Logs.Remote.Loki.Auth.Type = "bearer"
	cfg.Secrets.Server.Logs.Remote.Loki.Auth.BearerToken = "loki-secret-value"
	cfg.Secrets.Server.Token = "server-secret-value"
	cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"DNS_TOKEN": "dns-secret-value"}
	remote := remoteLoggingConfig(cfg, t.TempDir())
	if remote.Loki.BearerToken != "loki-secret-value" || !remote.Loki.Enabled {
		t.Fatalf("remote Loki config did not use secrets.yml credentials: %#v", remote.Loki)
	}
	for _, expected := range []string{"loki-secret-value", "server-secret-value", "dns-secret-value"} {
		found := false
		for _, secret := range remote.Secrets {
			if secret == expected {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("configured secret %q was not added to the remote redaction set", expected)
		}
	}
}
