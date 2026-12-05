package banner

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestRenderUsesResponsiveLayoutsAndSharedGroupBoundaries(t *testing.T) {
	banner := Banner{
		Micro: "ZIPCODES", MicroURL: "https://api.example.test",
		Groups: [][]Line{
			{{Plain: "ZIPCODES · 1.2.3", Fancy: "🚀 ZIPCODES · 📦 1.2.3"}},
			{{Icon: "🔒", Plain: "Running in mode: production"}},
			{{Icon: "📡", Plain: "Server: https://api.example.test"}},
		},
	}
	tests := []struct {
		name       string
		settings   Settings
		contains   []string
		notContain []string
	}{
		{name: "micro", settings: Settings{Width: 39, Emojis: true}, contains: []string{"ZIPCODES https://api.example.test"}, notContain: []string{"🚀", "╭"}},
		{name: "medium", settings: Settings{Width: 59, Emojis: true}, contains: []string{"ZIPCODES · 1.2.3", "Running in mode: production"}, notContain: []string{"🔒", "╭"}},
		{name: "large", settings: Settings{Width: 79, Emojis: true}, contains: []string{"🚀 ZIPCODES · 📦 1.2.3", "🔒 Running in mode: production"}, notContain: []string{"╭"}},
		{name: "xlarge", settings: Settings{Width: 120, Emojis: true}, contains: []string{"╭", "├", "╰"}, notContain: []string{"\n🚀 ZIPCODES"}},
		{name: "plain", settings: Settings{Width: 120, Terminal: true, Plain: true, Emojis: false}, contains: []string{"ZIPCODES · 1.2.3", "Server: https://api.example.test"}, notContain: []string{"🚀", "╭"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := Render(banner, test.settings)
			for _, expected := range test.contains {
				if !strings.Contains(got, expected) {
					t.Errorf("output %q does not contain %q", got, expected)
				}
			}
			for _, unexpected := range test.notContain {
				if strings.Contains(got, unexpected) {
					t.Errorf("output %q contains %q", got, unexpected)
				}
			}
		})
	}
}

func TestSmallLayoutPreservesAndWrapsTheFirstURL(t *testing.T) {
	banner := Banner{Micro: "ZIPCODES API", MicroURL: "https://api.example.test/a-very-long-path"}
	got := Render(banner, Settings{Width: 18, Emojis: true})
	if !strings.HasPrefix(got, "ZIPCODES API\n") {
		t.Fatalf("small layout must keep the full app name before the URL: %q", got)
	}
	if !strings.Contains(strings.ReplaceAll(got, "\n", ""), banner.MicroURL) {
		t.Fatalf("small layout truncated the first URL: %q", got)
	}
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if width := runewidth.StringWidth(line); width > 18 {
			t.Errorf("small layout line width = %d, want at most 18: %q", width, line)
		}
	}
}

func TestRenderMeasuresTerminalCellsForEmojiAndWideText(t *testing.T) {
	banner := Banner{Groups: [][]Line{
		{{Plain: "ZIPCODES · 1.2.3", Fancy: "🚀 ZIPCODES · 📦 1.2.3"}},
		{{Icon: "📡", Plain: "Server: https://例え.test"}},
	}}
	got := Render(banner, Settings{Width: 30, Emojis: true})
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if width := runewidth.StringWidth(line); width > 30 {
			t.Errorf("rendered line width = %d, want at most 30: %q", width, line)
		}
	}

	boxed := Render(banner, Settings{Width: 80, Emojis: true})
	for _, line := range strings.Split(strings.TrimSuffix(boxed, "\n"), "\n") {
		if width := runewidth.StringWidth(line); width > 80 {
			t.Errorf("boxed line width = %d, want at most 80: %q", width, line)
		}
	}
	if !strings.Contains(boxed, "╭") {
		t.Fatalf("fitting wide-character banner did not use a box: %q", boxed)
	}
}

func TestRenderColorsWrappedSegmentsWithoutCountingANSIWidth(t *testing.T) {
	got := Render(Banner{Groups: [][]Line{{{Plain: "Status: " + strings.Repeat("é", 20)}}}}, Settings{Width: 12, Colors: true})
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if width := runewidth.StringWidth(line); width > 12 {
			t.Errorf("colored line display width = %d, want at most 12: %q", width, line)
		}
	}
}

func TestRenderFallsBackToLargeLayoutWhenBoxWouldOverflow(t *testing.T) {
	line := "📡 Server: https://example.test/" + strings.Repeat("long-path/", 12)
	got := Render(Banner{Groups: [][]Line{{{Icon: "📡", Plain: strings.TrimPrefix(line, "📡 ")}}}}, Settings{Width: 80, Emojis: true})
	if strings.Contains(got, "╭") || !strings.Contains(got, "https://example.test/") || !strings.Contains(got, "long-path/") {
		t.Fatalf("long line should use wrapped large layout without truncation: %q", got)
	}
}

func TestRenderAfterLinesStayOutsideBoxAndUnwrapped(t *testing.T) {
	token := "Admin token (shown once): adm_sensitive"
	got := Render(Banner{Groups: [][]Line{{{Plain: "ZIPCODES · 1.2.3"}}}, After: []string{token}}, Settings{Width: 100, Emojis: true})
	if !strings.HasSuffix(got, token+"\n") || strings.Contains(got, "│  "+token) {
		t.Fatalf("after line was boxed or altered: %q", got)
	}
}
