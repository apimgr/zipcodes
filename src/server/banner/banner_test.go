package banner

import (
	"strings"
	"testing"

	common "github.com/apimgr/zipcodes/src/common/banner"
)

func TestServerBannerUsesSharedPlainRendererAndStandaloneToken(t *testing.T) {
	info := ServerBannerInfo{
		AppName: "ZIPCODES API", Version: "1.2.3", AppMode: "production",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
		URLs:            []string{"https://api.example.test/zipcodes"}, OnionAddress: "service.onion",
		I2PAddress: "service.b32.i2p", SMTPAddress: "mail.example.test", SMTPPort: 587,
		SetupToken: "adm_one_time", Lang: "en",
	}
	content := common.Render(serverBanner(info), common.Settings{Width: 80, Plain: true})
	for _, expected := range []string{
		"ZIPCODES API · 1.2.3", "Running in mode: production", "Tor: http://service.onion",
		"I2P: http://service.b32.i2p", "SMTP: mail.example.test:587",
		"Listening on https://api.example.test/zipcodes", "Server started on December 04, 2026 at 18:19:15 EST",
		"Admin token (shown once): adm_one_time",
	} {
		if !strings.Contains(content, expected) {
			t.Errorf("plain banner missing %q: %s", expected, content)
		}
	}
	if strings.Contains(content, "🚀") || strings.Contains(content, "╭") || strings.Contains(content, "_____") {
		t.Fatalf("plain banner contains decoration or ASCII art: %s", content)
	}
	tokenLine := "Admin token (shown once): adm_one_time"
	if !strings.HasSuffix(content, tokenLine+"\n") || strings.Contains(content, "│  "+tokenLine) {
		t.Fatalf("first-run token was not a standalone final line: %s", content)
	}
}

func TestServerBannerFancyLayoutUsesOnlyCataloguedLines(t *testing.T) {
	content := common.Render(serverBanner(ServerBannerInfo{
		AppName: "ZIPCODES", Version: "1.2.3", AppMode: "development",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST", URLs: []string{"https://api.example.test"}, Lang: "en",
	}), common.Settings{Width: 80, Emojis: true})
	for _, expected := range []string{"🚀 ZIPCODES · 📦 1.2.3", "🔧 Running in mode: development", "📡 Listening on https://api.example.test", "✅ Server started on"} {
		if !strings.Contains(content, expected) {
			t.Errorf("fancy banner missing %q: %s", expected, content)
		}
	}
	if strings.Contains(content, "_____") || strings.Contains(content, "🐛") {
		t.Fatalf("banner emitted forbidden ASCII art or debug line: %s", content)
	}
}

func TestMicroBannerKeepsURLAndTokenOutsideLayout(t *testing.T) {
	content := common.Render(serverBanner(ServerBannerInfo{
		AppName: "ZIPCODES", Version: "1.2.3", AppMode: "production",
		URLs: []string{"http://api.example.test:8080"}, SetupToken: "adm_token", Lang: "en",
	}), common.Settings{Width: 39, Emojis: true})
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "http://api.example.test:8080") || len([]rune(lines[0])) > 39 || lines[1] != "Admin token (shown once): adm_token" {
		t.Fatalf("micro banner output does not preserve URL/token rules: %q", content)
	}
}
