package overlay

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestI2PBase64UsesI2PAlphabet(t *testing.T) {
	raw := make([]byte, 387)
	raw[0], raw[1], raw[2] = 0xfb, 0xff, 0xfe
	priv := i2pBase64.EncodeToString(raw)
	if !strings.ContainsAny(priv, "-~") {
		t.Fatalf("I2P base64 does not contain replacement alphabet: %q", priv[:8])
	}
	decoded, err := i2pBase64.DecodeString(priv)
	if err != nil {
		t.Fatalf("decode I2P base64: %v", err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Fatal("I2P base64 round trip changed destination bytes")
	}
	standard := base64.StdEncoding.EncodeToString(raw)
	if strings.ContainsAny(standard, "-~") {
		t.Fatal("standard base64 unexpectedly used I2P replacement characters")
	}
}

func TestDestinationBytesIncludesCertificate(t *testing.T) {
	raw := make([]byte, 395)
	raw[385] = 0
	raw[386] = 8
	priv := i2pBase64.EncodeToString(raw)
	destination, err := destinationBytes(priv)
	if err != nil {
		t.Fatalf("destinationBytes: %v", err)
	}
	if len(destination) != 395 {
		t.Fatalf("destination length = %d, want 395", len(destination))
	}
}

func TestDestinationBytesRejectsMalformedKey(t *testing.T) {
	truncated := make([]byte, 390)
	truncated[386] = 8
	for _, key := range []string{"", "invalid", i2pBase64.EncodeToString(make([]byte, 386)), i2pBase64.EncodeToString(truncated)} {
		if _, err := destinationBytes(key); err == nil {
			t.Fatalf("destinationBytes(%q) succeeded", key)
		}
	}
}

func TestB32AddressShape(t *testing.T) {
	address := b32Address(make([]byte, 391))
	if len(address) != 60 || !strings.HasSuffix(address, ".b32.i2p") {
		t.Fatalf("unexpected I2P address shape %q", address)
	}
	if strings.ToLower(address) != address {
		t.Fatalf("address is not lowercase: %q", address)
	}
}

func TestWriteI2PHostnameUsesPublicModeOnCreateAndReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hostname")
	address := strings.Repeat("a", 52) + ".b32.i2p"
	if err := writeI2PHostname(path, address); err != nil {
		t.Fatalf("write hostname: %v", err)
	}
	assertHostnameMode := func(want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat hostname: %v", err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("hostname mode = %04o, want %04o", got, want)
		}
	}
	assertHostnameMode(0o644)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeI2PHostname(path, address); err != nil {
		t.Fatalf("reuse hostname: %v", err)
	}
	assertHostnameMode(0o644)
}

func TestI2PDConfigDisablesUnmanagedServices(t *testing.T) {
	certsDir := t.TempDir()
	config := i2pdConfig(64001, certsDir)
	if !strings.Contains(config, "certsdir = "+certsDir) {
		t.Fatalf("i2pd.conf missing packaged reseed certificate directory %q", certsDir)
	}
	for _, service := range []string{"[http]\nenabled = false", "[httpproxy]\nenabled = false", "[socksproxy]\nenabled = false", "[bob]\nenabled = false", "[i2cp]\nenabled = false", "[i2pcontrol]\nenabled = false", "[upnp]\nenabled = false"} {
		if !strings.Contains(config, service) {
			t.Errorf("i2pd.conf missing disabled service %q", service)
		}
	}
	if !strings.Contains(config, "notransit = true") || !strings.Contains(config, "floodfill = false") {
		t.Fatal("i2pd.conf must disable transit and floodfill")
	}
	if !strings.Contains(config, "log = stdout") || strings.Contains(config, "logfile =") {
		t.Fatal("i2pd logs must flow through the configured protocol log stream")
	}
}

func TestI2PConfigDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig()
	if defaults.SAMAddress != "" {
		t.Fatalf("default SAM address = %q, want empty", defaults.SAMAddress)
	}
	got := normalizedConfig(I2PConfig{})
	if got != defaults {
		t.Fatalf("normalized zero config = %#v, want %#v", got, defaults)
	}
	if err := validateConfig(defaults); err != nil {
		t.Fatalf("validate default config: %v", err)
	}
	cases := []struct {
		name   string
		change func(*I2PConfig)
	}{
		{"low virtual port", func(c *I2PConfig) { c.VirtualPort = 0 }},
		{"high virtual port", func(c *I2PConfig) { c.VirtualPort = 65536 }},
		{"negative inbound length", func(c *I2PConfig) { c.InboundLength = -1 }},
		{"high outbound length", func(c *I2PConfig) { c.OutboundLength = 8 }},
		{"zero inbound quantity", func(c *I2PConfig) { c.InboundQuantity = 0 }},
		{"high outbound quantity", func(c *I2PConfig) { c.OutboundQuantity = 17 }},
		{"short bootstrap timeout", func(c *I2PConfig) { c.BootstrapTimeout = 29 }},
		{"long bootstrap timeout", func(c *I2PConfig) { c.BootstrapTimeout = 601 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaults
			tc.change(&cfg)
			if err := validateConfig(cfg); err == nil {
				t.Fatal("validateConfig succeeded for invalid configuration")
			}
		})
	}
}

func TestResolveI2PProviderDoesNotProbeLocalhostWithoutExplicitSAM(t *testing.T) {
	provider, binary := resolveProvider(I2PConfig{Binary: filepath.Join(t.TempDir(), "missing-i2pd")})
	if provider != ProviderNone || binary != "" {
		t.Fatalf("resolveProvider without configured SAM = (%q, %q), want no provider", provider, binary)
	}
}

func TestResolveI2PDBinaryConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "i2pd")
	if err := os.WriteFile(binary, []byte("binary placeholder"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := resolveI2PDBinary(I2PConfig{Binary: binary})
	if err != nil || got != binary {
		t.Fatalf("resolve configured binary = %q, %v; want %q", got, err, binary)
	}
	if _, err := resolveI2PDBinary(I2PConfig{Binary: dir}); err == nil {
		t.Fatal("directory configured as i2pd binary was accepted")
	}
	missing := filepath.Join(dir, "missing")
	if _, err := resolveI2PDBinary(I2PConfig{Binary: missing}); !os.IsNotExist(err) {
		t.Fatalf("missing configured binary error = %v, want not-exist", err)
	}
}

func TestEnsureI2PDirectories(t *testing.T) {
	root := t.TempDir()
	dirs := Paths{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), Logs: filepath.Join(root, "logs")}
	if err := ensureI2PDirs(dirs); err != nil {
		t.Fatalf("ensure directories: %v", err)
	}
	for _, path := range []string{filepath.Join(dirs.Config, "i2p"), filepath.Join(dirs.Data, "i2p"), filepath.Join(dirs.Data, "i2p", "site")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat private directory %s: %v", path, err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("private directory %s mode = %04o, want 0700", path, info.Mode().Perm())
		}
	}
	logInfo, err := os.Stat(dirs.Logs)
	if err != nil {
		t.Fatal(err)
	}
	if logInfo.Mode().Perm() != 0o750 {
		t.Fatalf("log directory mode = %04o, want 0750", logInfo.Mode().Perm())
	}
	if err := ensureI2PDirs(Paths{Config: dirs.Config}); err == nil {
		t.Fatal("incomplete directory paths were accepted")
	}
}
