package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderTorConfig(t *testing.T) {
	cfg := TorConfig{
		UseNetwork: true, MaxCircuits: 32, CircuitTimeout: 60, SafeLogging: true,
		MaxStreamsPerCircuit: 100, CloseCircuitOnStreamLimit: true,
		BandwidthRate: "1 MB", BandwidthBurst: "2 MB", MaxMonthlyBandwidth: "100 GB",
		NumIntroPoints: 3, VirtualPort: 80,
	}
	files := TorFiles{
		DataDir: "/data/app/tor", HiddenService: "/data/app/tor/site",
		ControlPortFile: "/data/app/tor/control_port", PID: 1234, BackendPort: 64001,
	}
	contents, err := RenderTorConfig(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, directive := range []string{
		"SocksPort 127.0.0.1:auto", "SocksPolicy accept 127.0.0.1", "ControlPort 127.0.0.1:auto", "DisableNetwork 1",
		"SafeLogging 1", "MaxClientCircuitsPending 32", "CircuitBuildTimeout 60",
		"AccountingMax 100 GB", "ExitPolicy reject *:*", "PublishServerDescriptor 0", "VanguardsLiteEnabled 1",
		"HiddenServiceVersion 3", "HiddenServicePort 80 127.0.0.1:64001",
		"HiddenServiceExportCircuitID haproxy",
	} {
		if !strings.Contains(contents, directive) {
			t.Errorf("torrc is missing %q", directive)
		}
	}
	if strings.Contains(contents, "9050") || strings.Contains(contents, "9051") {
		t.Fatal("torrc contains a forbidden default Tor port")
	}
	cfg.UseNetwork = false
	contents, err = RenderTorConfig(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(contents, "SocksPort 0") {
		t.Fatal("outbound Tor is disabled but SocksPort is not 0")
	}
	if strings.Contains(contents, "SocksPolicy accept") {
		t.Fatal("outbound Tor is disabled but SOCKS access policy remains enabled")
	}
}

func TestRenderTorConfigRejectsInvalidValues(t *testing.T) {
	cfg := TorConfig{MaxCircuits: 32, CircuitTimeout: 60, MaxStreamsPerCircuit: 100, BandwidthRate: "1 MB", BandwidthBurst: "2 MB", NumIntroPoints: 3, VirtualPort: 80}
	files := TorFiles{DataDir: "/data/tor", HiddenService: "/data/tor/site", ControlPortFile: "/data/tor/control_port", PID: 1234, BackendPort: 64001}
	cfg.BandwidthRate = "1 MB\nControlPort 0"
	if _, err := RenderTorConfig(cfg, files); err == nil {
		t.Fatal("configuration injection was accepted")
	}
	cfg.BandwidthRate = "1 MB"
	files.BackendPort = 64002
	if _, err := RenderTorConfig(cfg, files); err != nil {
		t.Fatalf("a valid backend port was rejected: %v", err)
	}
	files.BackendPort = 0
	if _, err := RenderTorConfig(cfg, files); err == nil {
		t.Fatal("zero backend port was accepted")
	}
}

func TestValidateTorConfigCoversSupportedRangesAndInjection(t *testing.T) {
	base := TorConfig{
		MaxCircuits: 32, CircuitTimeout: 60, MaxStreamsPerCircuit: 100,
		BandwidthRate: "1 MB", BandwidthBurst: "2 MB", NumIntroPoints: 3, VirtualPort: 80,
	}
	if err := ValidateTorConfig(base); err != nil {
		t.Fatalf("valid Tor configuration: %v", err)
	}
	invalid := []struct {
		name string
		edit func(*TorConfig)
	}{
		{"circuits", func(cfg *TorConfig) { cfg.MaxCircuits = 0 }},
		{"circuit timeout", func(cfg *TorConfig) { cfg.CircuitTimeout = 301 }},
		{"stream limit", func(cfg *TorConfig) { cfg.MaxStreamsPerCircuit = 9 }},
		{"intro points", func(cfg *TorConfig) { cfg.NumIntroPoints = 11 }},
		{"virtual port", func(cfg *TorConfig) { cfg.VirtualPort = 0 }},
		{"rate injection", func(cfg *TorConfig) { cfg.BandwidthRate = "1 MB\nControlPort 0" }},
		{"burst missing", func(cfg *TorConfig) { cfg.BandwidthBurst = " " }},
		{"monthly injection", func(cfg *TorConfig) { cfg.MaxMonthlyBandwidth = "1 GB\nControlPort 0" }},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.edit(&cfg)
			if err := ValidateTorConfig(cfg); err == nil {
				t.Fatal("invalid Tor configuration was accepted")
			}
		})
	}
}

func TestEnsureTorFilesAndWriteTorConfig(t *testing.T) {
	root := t.TempDir()
	dirs := Paths{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data")}
	if err := EnsureTorFiles(dirs); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dirs.Config, "tor"), filepath.Join(dirs.Data, "tor"), filepath.Join(dirs.Data, "tor", "site")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("directory %s mode = %04o, want 0700", path, info.Mode().Perm())
		}
	}
	torrc := filepath.Join(dirs.Config, "tor", "torrc")
	if err := WriteTorConfig(torrc, "SocksPort 0\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(torrc)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("torrc mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := WriteTorConfig(torrc, "ControlPort 127.0.0.1:auto\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(torrc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "ControlPort 127.0.0.1:auto\n" {
		t.Fatalf("torrc contents = %q", data)
	}
}
