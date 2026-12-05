package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintClientBannerUsesSharedPlainRenderer(t *testing.T) {
	var output bytes.Buffer
	if err := printClientStartupBanner("zipcodes-cli", "1.2.3", "https://api.example.test", "en", &output, false, nil); err != nil {
		t.Fatalf("printClientStartupBanner() error = %v", err)
	}
	content := output.String()
	for _, want := range []string{"zipcodes-cli · 1.2.3", "Server: https://api.example.test"} {
		if !strings.Contains(content, want) {
			t.Errorf("client banner missing %q: %q", want, content)
		}
	}
	if strings.Contains(content, "🚀") || strings.Contains(content, "╭") || strings.Contains(content, "_____") {
		t.Fatalf("non-terminal client banner contains decoration or ASCII art: %q", content)
	}
}

func TestClientBannerHeaderMatchesSharedBannerLines(t *testing.T) {
	plainTitle, fancyTitle, plainServer, fancyServer := clientBannerHeaders("zipcodes-cli", "1.2.3", "https://api.example.test", "en")
	if plainTitle != "zipcodes-cli · 1.2.3" || plainServer != "Server: https://api.example.test" {
		t.Fatalf("plain TUI header = %q / %q", plainTitle, plainServer)
	}
	if fancyTitle != "🚀 zipcodes-cli · 📦 1.2.3" || fancyServer != "📡 Server: https://api.example.test" {
		t.Fatalf("fancy TUI header = %q / %q", fancyTitle, fancyServer)
	}
}
