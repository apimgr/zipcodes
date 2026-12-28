package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParsePortSpec(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    []int
		wantErr bool
	}{
		{name: "empty uses default", value: ""},
		{name: "whitespace uses default", value: "   "},
		{name: "single", value: "8090", want: []int{8090}},
		{name: "dual with whitespace", value: " 80, 443 ", want: []int{80, 443}},
		{name: "dual with colon", value: "80:443", want: []int{80, 443}},
		{name: "https only comma pair", value: "0,443", want: []int{0, 443}},
		{name: "https only colon pair", value: "0:443", want: []int{0, 443}},
		{name: "https only none comma pair", value: "none,443", want: []int{0, 443}},
		{name: "https only none colon pair", value: "none:443", want: []int{0, 443}},
		{name: "https only false comma pair", value: "FALSE,443", want: []int{0, 443}},
		{name: "https only disabled colon pair", value: "disabled:443", want: []int{0, 443}},
		{name: "zero is invalid", value: "0", wantErr: true},
		{name: "falsey word is invalid by itself", value: "none", wantErr: true},
		{name: "zero https port is invalid", value: "8080,0", wantErr: true},
		{name: "zero https port is invalid with colon", value: "8080:0", wantErr: true},
		{name: "too many ports", value: "80,443,8443", wantErr: true},
		{name: "mixed separators with too many ports", value: "80,443:8443", wantErr: true},
		{name: "nonnumeric", value: "http", wantErr: true},
		{name: "out of range", value: "65536", wantErr: true},
		{name: "empty pair", value: "80,", wantErr: true},
		{name: "empty mixed pair", value: "80, :443", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParsePortSpec(test.value)
			if (err != nil) != test.wantErr {
				t.Fatalf("ParsePortSpec(%q) error = %v, wantErr %t", test.value, err, test.wantErr)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("ParsePortSpec(%q) = %v, want %v", test.value, got, test.want)
			}
		})
	}
}

func TestLoadFileAcceptsDualPortSpec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: \"8090,8443\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Port != "8090,8443" {
		t.Fatalf("server.port = %q, want %q", cfg.Server.Port, "8090,8443")
	}
}

func TestLoadFileRejectsZeroPortForStartupFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: \"0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Port != "" {
		t.Fatalf("invalid server.port = %q, want empty for startup fallback", cfg.Server.Port)
	}
}
