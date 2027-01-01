package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
)

func TestConfigReloadManagerWatchesResolvedAssetsDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	assetsDir := filepath.Join(dataDir, "assets")
	for _, directory := range []string{configDir, assetsDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assetPath := filepath.Join(assetsDir, "logo.svg")
	if err := os.WriteFile(assetPath, []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManagerWithAssets(configPath, assetsDir, DefaultConfig(), nil)
	if !slices.Contains(manager.watchedPaths(), assetPath) || slices.Contains(manager.watchedPaths(), filepath.Join(configDir, "assets")) {
		t.Fatalf("watched paths do not use the runtime data assets directory: %v", manager.watchedPaths())
	}
}

func TestConfigReloadManagerKeepsLastGoodDropIn(t *testing.T) {
	directory := t.TempDir()
	dropIns := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropIns, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	brandingPath := filepath.Join(dropIns, "branding.yml")
	if err := os.WriteFile(brandingPath, []byte("branding:\n  title: Original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManager(configPath, DefaultConfig(), nil)
	if err := os.WriteFile(brandingPath, []byte("server:\n  branding: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%v, %v), want a successful changed snapshot", changed, err)
	}
	if got := manager.Current().Server.Branding.Title; got != "Original" {
		t.Fatalf("branding title after invalid reload = %q, want last known-good value", got)
	}
}

func TestConfigReloadManagerReadsAndWatchesExternalDropInSymlink(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dropIns := filepath.Join(configDir, "server.d")
	externalDir := filepath.Join(root, "external")
	for _, directory := range []string{dropIns, externalDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkedDropIn := filepath.Join(externalDir, "branding.yml")
	if err := os.WriteFile(linkedDropIn, []byte("branding:\n  title: External first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(linkedDropIn, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dropIns, "50-external.yml")
	if err := os.Symlink(linkedDropIn, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	initial, err := LoadReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManager(configPath, initial, nil)
	if got := manager.Current().Server.Branding.Title; got != "External first" {
		t.Fatalf("initial linked drop-in title = %q", got)
	}
	if err := os.WriteFile(linkedDropIn, []byte("branding:\n  title: External second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%t, %v), want external drop-in change", changed, err)
	}
	if got := manager.Current().Server.Branding.Title; got != "External second" {
		t.Fatalf("reloaded linked drop-in title = %q", got)
	}
	if info, err := os.Stat(linkedDropIn); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("external drop-in target mode = %v, %v; want unchanged 0644", info, err)
	}
}

func TestConfigReloadManagerUsesPinnedSecretsTargetAfterSymlinkRetarget(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	firstTargetDir := filepath.Join(root, "first")
	secondTargetDir := filepath.Join(root, "second")
	for _, directory := range []string{configDir, firstTargetDir, secondTargetDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(configDir, "secrets.yml")
	firstTarget := filepath.Join(firstTargetDir, "secrets.yml")
	secondTarget := filepath.Join(secondTargetDir, "secrets.yml")
	if err := os.WriteFile(firstTarget, []byte("db:\n  token: first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondTarget, []byte("db:\n  token: retargeted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstTarget, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	pinnedTarget, err := projectpaths.ResolveAppFileTarget(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManagerWithResolvedPaths(configPath, pinnedTarget, "", DefaultConfig(), nil)
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(firstTarget, []byte("db:\n  token: pinned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%t, %v), want pinned secrets change", changed, err)
	}
	if got := manager.Current().Secrets.Server.Database.Token; got != "pinned" {
		t.Fatalf("reloaded secrets token = %q, want pinned target value", got)
	}
}

func TestConfigReloadManagerMarksRestartSettings(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManager(configPath, DefaultConfig(), nil)
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n  port: 8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reload(); err != nil {
		t.Fatal(err)
	}
	if !manager.PendingRestart() {
		t.Fatal("port change did not set pending restart")
	}
	if got := manager.RestartSettings(); len(got) != 1 || got[0] != "server.port" {
		t.Fatalf("restart settings = %v, want [server.port]", got)
	}
}

func TestConfigReloadManagerUsesSharedBooleanParser(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  ssl:\n    enabled: no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManager(configPath, DefaultConfig(), nil)
	if err := os.WriteFile(configPath, []byte("ssl:\n  enabled: yep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%t, %v), want changed config", changed, err)
	}
	if !manager.Current().Server.SSL.Enabled {
		t.Fatal("reload did not parse the shared truthy value")
	}
}

func TestConfigReloadManagerRestoresWebhookURLsFromSecrets(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(directory, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("contact:\n  general:\n    webhooks_generic: https://old.example.test/hook\n    webhooks_generic_secret: signing-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewConfigReloadManager(configPath, DefaultConfig(), nil)
	if err := os.WriteFile(secretPath, []byte("contact:\n  general:\n    webhooks_generic: https://new.example.test/hook\n    webhooks_generic_secret: signing-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%v, %v), want changed", changed, err)
	}
	if got := manager.Current().Server.Contact.General.Webhooks["generic"]; got != "https://new.example.test/hook" {
		t.Fatalf("reloaded webhook URL = %q, want updated secret-stored URL", got)
	}
	if got := manager.Current().Secrets.Server.Contact.General.Webhooks["generic_secret"]; got != "signing-secret" {
		t.Fatalf("reloaded webhook signing secret = %q, want unchanged secret", got)
	}
}

func TestConfigReloadManagerKeepsLastGoodSecretsWhenCurrentFileIsInvalid(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(directory, "secrets.yml")
	const token = "adm_0123456789abcdefghijklmnopqrstuv"
	if err := os.WriteFile(secretPath, []byte("server:\n  operator_token: "+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initial := DefaultConfig()
	initial.Secrets.Server.Token = token
	manager := NewConfigReloadManager(configPath, initial, nil)
	if err := os.WriteFile(secretPath, []byte("server:\n  operator_token: [invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%t, %v), want changed snapshot retaining last-good secrets", changed, err)
	}
	current := manager.Current().Secrets
	if current.Unavailable || current.InvalidToken || current.Server.Token != token {
		t.Fatalf("invalid edit displaced last-good secrets: %+v", current)
	}
}

func TestConfigReloadManagerRecoversUnavailableSecretsAfterRepair(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  api_version: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(directory, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("server:\n  operator_token: [invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initial := DefaultConfig()
	initial.Secrets = SecretsConfig{Unavailable: true, ErrorLine: 2}
	manager := NewConfigReloadManager(configPath, initial, nil)
	const token = "adm_0123456789abcdefghijklmnopqrstuv"
	if err := os.WriteFile(secretPath, []byte("server:\n  operator_token: "+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := manager.Reload(); err != nil || !changed {
		t.Fatalf("Reload() = (%t, %v), want repaired secrets snapshot", changed, err)
	}
	current := manager.Current().Secrets
	if current.Unavailable || current.InvalidToken || current.Server.Token != token {
		t.Fatalf("repaired secrets did not become available: %+v", current)
	}
}

func TestOverlayConfigurationChangesAreHotReloaded(t *testing.T) {
	hot, restart := categorizeConfigChanges([]string{"tor.enabled", "tor.publish_address", "i2p.enabled"})
	if len(restart) != 0 {
		t.Fatalf("overlay settings require restart: %v", restart)
	}
	if !slices.Equal(hot, []string{"tor.enabled", "tor.publish_address", "i2p.enabled"}) {
		t.Fatalf("hot overlay settings = %v", hot)
	}
}
