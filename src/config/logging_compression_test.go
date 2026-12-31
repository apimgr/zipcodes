package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEffectiveLogCompressionUsesGlobalDefaultAndAuditOverride(t *testing.T) {
	var cfg ServerConfig
	if err := yaml.Unmarshal([]byte("logging:\n  compress: true\n  audit_log:\n    compress: false\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.Logs.Compress {
		t.Fatal("global log compression was not decoded")
	}
	if cfg.Server.Logs.Audit.Compress == nil || *cfg.Server.Logs.Audit.Compress {
		t.Fatal("explicit false audit compression was not retained")
	}
	if got := EffectiveLogCompression(cfg.Server.Logs, LogFileConfig{}); !got {
		t.Fatal("log kinds without an override did not inherit global compression")
	}
	if got := EffectiveLogCompression(cfg.Server.Logs, cfg.Server.Logs.Audit); got {
		t.Fatal("audit compression did not honor its explicit false override")
	}
}

func TestEffectiveLogCompressionAuditInheritsGlobalWhenUnset(t *testing.T) {
	logs := LoggingConfig{Compress: true}
	if got := EffectiveLogCompression(logs, LogFileConfig{}); !got {
		t.Fatal("audit compression did not inherit global compression")
	}
}
