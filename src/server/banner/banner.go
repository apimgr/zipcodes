package banner

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/output"
	"github.com/apimgr/zipcodes/src/logging"
	"golang.org/x/term"
)

// ServerBannerInfo contains all resolved startup data shown by the server banner.
type ServerBannerInfo struct {
	AppName         string
	Version         string
	AppMode         string
	StartupDatetime string
	URLs            []string
	OnionAddress    string
	I2PAddress      string
	SMTPAddress     string
	SMTPPort        int
	SetupToken      string
	ForceColor      *bool
	ForceEmoji      *bool
	ColorSetting    string
	Lang            string
}

// PrintServerStartupBanner writes the startup banner and optional first-run
// token as one locked stdout operation.
func PrintServerStartupBanner(info ServerBannerInfo) error {
	width, _, _ := term.GetSize(int(os.Stdout.Fd()))
	terminal := term.IsTerminal(int(os.Stdout.Fd()))
	if width <= 0 {
		width = 80
	}
	emojis := output.EmojiEnabledWithSetting(info.ForceEmoji)
	plain := !terminal || !emojis
	colors := output.ColorEnabledWithSetting(info.ForceColor, os.Getenv("ZIPCODES_OUTPUT_COLOR"), info.ColorSetting, os.Stdout, os.Getenv("NO_COLOR"), os.Getenv("TERM"))
	_, err := logging.WriteConsole([]byte(render(info, width, emojis, colors, plain)))
	return err
}

func render(info ServerBannerInfo, width int, emojis, colors, plain bool) string {
	name := strings.Join(strings.Fields(strings.ToUpper(strings.TrimSpace(info.AppName))), " ")
	if name == "" {
		name = "ZIPCODES"
	}
	mode := localizedMode(info.Lang, info.AppMode)
	modeLabel := i18n.T(info.Lang, "cli.running_in_mode_label", nil)
	listeningLabel := i18n.T(info.Lang, "cli.listening_on", nil)
	startedLabel := i18n.T(info.Lang, "cli.server_started_on", nil)
	var lines []string
	if plain {
		lines = append(lines, fmt.Sprintf("%s v%s", name, info.Version), ansi(colors, "10", fmt.Sprintf("%s: %s", modeLabel, mode)))
		if info.OnionAddress != "" {
			lines = append(lines, fmt.Sprintf("%s: http://%s", i18n.T(info.Lang, "web.health.tor", nil), info.OnionAddress))
		}
		if info.I2PAddress != "" {
			lines = append(lines, fmt.Sprintf("%s: http://%s", i18n.T(info.Lang, "web.health.i2p", nil), info.I2PAddress))
		}
		if info.SMTPAddress != "" {
			lines = append(lines, fmt.Sprintf("%s: %s:%d", i18n.T(info.Lang, "cli.smtp", nil), info.SMTPAddress, info.SMTPPort))
		}
		for _, address := range info.URLs {
			lines = append(lines, ansi(colors, "14", fmt.Sprintf("%s: %s", listeningLabel, address)))
		}
		lines = append(lines, ansi(colors, "10", fmt.Sprintf("%s: %s", startedLabel, info.StartupDatetime)))
	} else {
		header := name + " v" + info.Version
		if emojis {
			header = "🚀 " + header
		}
		lines = append(lines, ansi(colors, "13", header))
		if width >= 80 {
			lines = append(lines, asciiArt()...)
		}
		icon := "🔒"
		if strings.HasPrefix(info.AppMode, "development") {
			icon = "🔧"
		} else if strings.HasPrefix(info.AppMode, "debug") {
			icon = "🐛"
		}
		if !emojis {
			icon = ""
		}
		modeLine := strings.TrimSpace(icon + " " + modeLabel + ": " + mode)
		lines = append(lines, ansi(colors, "10", modeLine))
		if info.OnionAddress != "" {
			lines = append(lines, overlayLine(emojis, "🧅", i18n.T(info.Lang, "web.health.tor", nil), "http://"+info.OnionAddress))
		}
		if info.I2PAddress != "" {
			lines = append(lines, overlayLine(emojis, "🔗", i18n.T(info.Lang, "web.health.i2p", nil), "http://"+info.I2PAddress))
		}
		if info.SMTPAddress != "" {
			lines = append(lines, overlayLine(emojis, "📧", i18n.T(info.Lang, "cli.smtp", nil), fmt.Sprintf("%s:%d", info.SMTPAddress, info.SMTPPort)))
		}
		for _, address := range info.URLs {
			if strings.HasPrefix(info.AppMode, "development") {
				if strings.Contains(address, "[") {
					lines = append(lines, overlayLine(emojis, "🌍", i18n.T(info.Lang, "cli.ipv6", nil), address))
				} else if strings.HasPrefix(address, "http://") {
					lines = append(lines, overlayLine(emojis, "🌐", i18n.T(info.Lang, "cli.http", nil), address))
				}
			}
			lines = append(lines, overlayLine(emojis, "📡", listeningLabel, address))
		}
		lines = append(lines, overlayLine(emojis, "✅", startedLabel, info.StartupDatetime))
	}

	var output strings.Builder
	switch {
	case width >= 80 && !plain:
		writeBox(&output, lines, width)
	case width >= 60:
		writeWrapped(&output, lines, width)
	case width >= 40:
		minimalLines := []string{name + " " + info.Version, mode}
		if len(info.URLs) > 0 {
			minimalLines = append(minimalLines, hostAndPort(info.URLs[0]))
		}
		writeWrapped(&output, minimalLines, width)
	default:
		port := ""
		if len(info.URLs) > 0 {
			port = portOnly(info.URLs[0])
		}
		suffix := ""
		if port != "" {
			suffix += " :" + port
		}
		if info.SetupToken != "" {
			suffix += " [" + i18n.T(info.Lang, "cli.setup_required", nil) + "]"
		}
		output.WriteString(truncateRunes(name, max(0, width-runeCount(suffix))) + suffix + "\n")
	}
	if info.SetupToken != "" {
		output.WriteString(i18n.T(info.Lang, "cli.admin_token_shown_once", map[string]any{"token": info.SetupToken}))
		output.WriteByte('\n')
	}
	return output.String()
}

func localizedMode(lang, mode string) string {
	debugging := strings.HasSuffix(mode, " [debugging]")
	base := strings.TrimSuffix(mode, " [debugging]")
	key := "web.health.mode_" + base
	localized := i18n.T(lang, key, nil)
	if localized == key {
		localized = base
	}
	if debugging {
		localized += " (" + i18n.T(lang, "web.health.debugging", nil) + ")"
	}
	return localized
}

func overlayLine(emojis bool, icon, label, value string) string {
	if !emojis {
		icon = ""
	}
	return strings.TrimSpace(icon + " " + label + ": " + value)
}

func ansi(enabled bool, color, value string) string {
	if !enabled {
		return value
	}
	return output.ANSIColor(color, value)
}

func asciiArt() []string {
	return []string{
		`  _____ _ _____`,
		` |_   _| |  _  |`,
		`   | | | | |_) |`,
		`   | | | |  __/`,
		`   |_| |_|_|`,
	}
}

func writeBox(target *strings.Builder, lines []string, terminalWidth int) {
	boxWidth := terminalWidth
	if boxWidth > 80 {
		boxWidth = 80
	}
	if boxWidth < 10 {
		boxWidth = 10
	}
	innerWidth := boxWidth - 4
	target.WriteString("╭" + strings.Repeat("─", boxWidth-2) + "╮\n")
	for index, line := range lines {
		if index > 0 {
			target.WriteString("├" + strings.Repeat("─", boxWidth-2) + "┤\n")
		}
		visible := visibleText(line)
		if runeCount(visible) > innerWidth {
			for _, part := range wrapRunes(visible, innerWidth) {
				target.WriteString("│  " + part + strings.Repeat(" ", max(0, innerWidth-runeCount(part))) + "  │\n")
			}
			continue
		}
		target.WriteString("│  " + line + strings.Repeat(" ", max(0, innerWidth-runeCount(visible))) + "  │\n")
	}
	target.WriteString("╰" + strings.Repeat("─", boxWidth-2) + "╯\n")
}

func writeWrapped(target *strings.Builder, lines []string, width int) {
	for _, line := range lines {
		visible := visibleText(line)
		if runeCount(visible) <= width {
			target.WriteString(line + "\n")
			continue
		}
		for _, part := range wrapRunes(visible, width) {
			target.WriteString(part + "\n")
		}
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}

func wrapRunes(value string, width int) []string {
	if width < 1 {
		return []string{value}
	}
	runes := []rune(value)
	var parts []string
	for len(runes) > width {
		parts = append(parts, string(runes[:width]))
		runes = runes[width:]
	}
	return append(parts, string(runes))
}

func runeCount(value string) int { return len([]rune(value)) }

func visibleText(value string) string {
	var visible strings.Builder
	for index := 0; index < len(value); {
		if value[index] == '\x1b' && index+1 < len(value) && value[index+1] == '[' {
			index += 2
			for index < len(value) && (value[index] < '@' || value[index] > '~') {
				index++
			}
			if index < len(value) {
				index++
			}
			continue
		}
		visible.WriteByte(value[index])
		index++
	}
	return visible.String()
}

func hostAndPort(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		if parsed.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

func portOnly(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	if port := parsed.Port(); port != "" {
		return port
	}
	if parsed.Scheme == "https" {
		return "443"
	}
	return "80"
}
