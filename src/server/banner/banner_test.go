package banner

import (
	"strings"
	"testing"
)

func TestRenderPlainStartupBannerIncludesResolvedDataAndUnboxedToken(t *testing.T) {
	info := ServerBannerInfo{
		AppName: "Zipcodes API", Version: "1.2.3", AppMode: "production",
		StartupDatetime: "November 27, 2026 at 09:30:00 EST",
		URLs:            []string{"https://api.example.test/zipcodes"}, OnionAddress: "service.onion",
		I2PAddress: "service.b32.i2p", SMTPAddress: "mail.example.test", SMTPPort: 587,
		SetupToken: "adm_one_time", Lang: "en",
	}
	content := render(info, 80, false, false, true)
	for _, expected := range []string{
		"ZIPCODES API v1.2.3", "Running in mode: Production", "Tor: http://service.onion",
		"I2P: http://service.b32.i2p", "SMTP: mail.example.test:587",
		"Listening on: https://api.example.test/zipcodes", "Server started on: November 27, 2026 at 09:30:00 EST",
		"Admin token (shown once): adm_one_time",
	} {
		if !strings.Contains(content, expected) {
			t.Errorf("plain banner missing %q: %s", expected, content)
		}
	}
	if strings.Contains(content, "🚀") || strings.Contains(content, "╭") {
		t.Fatalf("plain banner contains decorative output: %s", content)
	}
	tokenLine := "Admin token (shown once): adm_one_time"
	if !strings.HasSuffix(content, tokenLine+"\n") || strings.Contains(content, "│  "+tokenLine) {
		t.Fatalf("first-run token was not a standalone final line: %s", content)
	}
}

func TestRenderMicroBannerFitsBeforeSeparateTokenLine(t *testing.T) {
	content := render(ServerBannerInfo{
		AppName: "Long Custom Server Name", Version: "1.2.3", AppMode: "production",
		URLs: []string{"http://api.example.test:8080"}, SetupToken: "adm_token", Lang: "en",
	}, 20, false, false, false)
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) != 2 || len([]rune(lines[0])) > 20 || lines[1] != "Admin token (shown once): adm_token" {
		t.Fatalf("micro banner output does not fit: %q", content)
	}
}

func TestRenderKeepsColorWithoutEmojis(t *testing.T) {
	content := render(ServerBannerInfo{
		AppName: "Zipcodes", Version: "1.2.3", AppMode: "development",
		StartupDatetime: "November 27, 2026 at 09:30:00 EST",
		URLs:            []string{"http://api.example.test:8080"}, OnionAddress: "service.onion",
		I2PAddress: "service.b32.i2p", SMTPAddress: "mail.example.test", SMTPPort: 587, Lang: "en",
	}, 80, false, true, false)
	for _, icon := range []string{"🚀", "🔒", "🔧", "🐛", "🧅", "🔗", "📧", "🌍", "🌐", "📡", "✅"} {
		if strings.Contains(content, icon) {
			t.Errorf("banner contains emoji %q while emoji output is disabled: %s", icon, content)
		}
	}
	if !strings.Contains(content, "\x1b[38;5;13m") {
		t.Fatalf("explicit color output was not preserved: %q", content)
	}
}

func TestRenderKeepsEmojisWhenANSIColorIsDisabled(t *testing.T) {
	content := render(ServerBannerInfo{AppName: "Zipcodes", Version: "1.2.3", AppMode: "production", Lang: "en"}, 80, true, false, false)
	if !strings.Contains(content, "🚀 ZIPCODES v1.2.3") {
		t.Fatalf("emoji output was suppressed when only ANSI color was disabled: %s", content)
	}
	if strings.Contains(content, "\x1b[") {
		t.Fatalf("ANSI color was emitted while color was disabled: %q", content)
	}
}
