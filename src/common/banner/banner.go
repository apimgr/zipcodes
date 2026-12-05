package banner

import (
	"io"
	"os"
	"strings"

	"github.com/apimgr/zipcodes/src/common/output"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

type Line struct {
	Icon  string
	Plain string
	Fancy string
}

type Banner struct {
	Micro        string
	MicroURL     string
	Groups       [][]Line
	After        []string
	ColorSetting string
	ForceColor   *bool
	ForceEmoji   *bool
}

type Settings struct {
	Width    int
	Terminal bool
	NoColor  string
	Term     string
	Colors   bool
	Emojis   bool
	Plain    bool
}

func DetectSettings(writer io.Writer, colorSetting string, forceColor, forceEmoji *bool) Settings {
	file, ok := writer.(*os.File)
	terminal := ok && term.IsTerminal(int(file.Fd()))
	width := 80
	if terminal {
		if columns, _, err := term.GetSize(int(file.Fd())); err == nil && columns > 0 {
			width = columns
		}
	}
	noColor, terminalType := os.Getenv("NO_COLOR"), os.Getenv("TERM")
	emojis := output.EmojiEnabledFor(noColor, terminalType, forceEmoji, terminal)
	colors := output.ColorEnabledSettingFor(forceColor, os.Getenv("ZIPCODES_OUTPUT_COLOR"), colorSetting, noColor, terminalType, terminal)
	return Settings{Width: width, Terminal: terminal, NoColor: noColor, Term: terminalType, Colors: colors, Emojis: emojis, Plain: !terminal || noColor != "" || terminalType == "dumb" || !emojis}
}

func Render(b Banner, settings Settings) string {
	width := settings.Width
	if width <= 0 {
		width = 80
	}
	var result strings.Builder
	if settings.Plain {
		for _, group := range renderedGroups(b.Groups, false) {
			for _, line := range group {
				writeColoredWrapped(&result, line, width, settings.Colors)
			}
		}
	} else if width < 40 {
		name := strings.TrimSpace(b.Micro)
		if b.MicroURL != "" {
			name = truncate(name, max(0, width-visibleWidth(b.MicroURL)-1))
			result.WriteString(strings.TrimSpace(name+" "+truncate(b.MicroURL, width)) + "\n")
		} else {
			result.WriteString(truncate(name, width) + "\n")
		}
	} else if width < 60 {
		for _, group := range renderedGroups(b.Groups, false) {
			for _, line := range group {
				writeColoredWrapped(&result, line, width, settings.Colors)
			}
		}
	} else if width < 80 {
		for _, group := range renderedGroups(b.Groups, settings.Emojis) {
			for _, line := range group {
				writeColoredWrapped(&result, line, width, settings.Colors)
			}
		}
	} else if boxWidth, ok := fittingBoxWidth(renderedGroups(b.Groups, settings.Emojis), width); ok {
		writeBox(&result, renderedGroups(b.Groups, settings.Emojis), boxWidth, settings.Colors)
	} else {
		for _, group := range renderedGroups(b.Groups, settings.Emojis) {
			for _, line := range group {
				writeColoredWrapped(&result, line, width, settings.Colors)
			}
		}
	}
	for _, line := range b.After {
		result.WriteString(line)
		result.WriteByte('\n')
	}
	return result.String()
}

func renderedGroups(groups [][]Line, withIcons bool) [][]string {
	result := make([][]string, 0, len(groups))
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		lines := make([]string, 0, len(group))
		for _, line := range group {
			value := line.Plain
			if withIcons {
				if line.Fancy != "" {
					value = line.Fancy
				} else if line.Icon != "" {
					value = line.Icon + " " + value
				}
			}
			lines = append(lines, value)
		}
		result = append(result, lines)
	}
	return result
}

func Print(b Banner, writer io.Writer) error {
	if writer == nil {
		writer = os.Stdout
	}
	settings := DetectSettings(writer, b.ColorSetting, b.ForceColor, b.ForceEmoji)
	data := []byte(Render(b, settings))
	if file, ok := writer.(*os.File); ok && file == os.Stdout {
		_, err := logging.WriteConsole(data)
		return err
	}
	_, err := writer.Write(data)
	return err
}

func writeBox(target *strings.Builder, groups [][]string, width int, colors bool) {
	target.WriteString("╭" + strings.Repeat("─", width-2) + "╮\n")
	for groupIndex, group := range groups {
		if groupIndex > 0 {
			target.WriteString("├" + strings.Repeat("─", width-2) + "┤\n")
		}
		for _, line := range group {
			inner := width - 4
			for _, part := range wrap(line, inner) {
				visible := visibleWidth(part)
				target.WriteString("│  " + colorLine(part, colors) + strings.Repeat(" ", max(0, inner-visible)) + "  │\n")
			}
		}
	}
	target.WriteString("╰" + strings.Repeat("─", width-2) + "╯\n")
}

func fittingBoxWidth(groups [][]string, terminalWidth int) (int, bool) {
	maximum := 0
	for _, group := range groups {
		for _, line := range group {
			if value := visibleWidth(line); value > maximum {
				maximum = value
			}
		}
	}
	width := maximum + 4
	if width < 10 {
		width = 10
	}
	return width, width <= terminalWidth
}

func writeColoredWrapped(target *strings.Builder, value string, width int, colors bool) {
	for _, part := range wrap(value, width) {
		target.WriteString(colorLine(part, colors))
		target.WriteByte('\n')
	}
}

func wrap(value string, width int) []string {
	if width < 1 {
		return []string{value}
	}
	if visibleWidth(value) <= width {
		return []string{value}
	}
	var parts []string
	var part strings.Builder
	partWidth := 0
	for _, valueRune := range value {
		runeWidth := runewidth.RuneWidth(valueRune)
		if partWidth > 0 && partWidth+runeWidth > width {
			parts = append(parts, part.String())
			part.Reset()
			partWidth = 0
		}
		part.WriteRune(valueRune)
		partWidth += runeWidth
	}
	if part.Len() > 0 {
		parts = append(parts, part.String())
	}
	return parts
}

func visibleWidth(value string) int { return runewidth.StringWidth(value) }

func colorLine(value string, enabled bool) string {
	if !enabled {
		return value
	}
	return output.ANSIColor("14", value)
}

func truncate(value string, width int) string {
	if width < 1 {
		return ""
	}
	if visibleWidth(value) <= width {
		return value
	}
	var result strings.Builder
	available := width - visibleWidth("…")
	if available < 0 {
		return ""
	}
	used := 0
	for _, valueRune := range value {
		runeWidth := runewidth.RuneWidth(valueRune)
		if used+runeWidth > available {
			break
		}
		result.WriteRune(valueRune)
		used += runeWidth
	}
	return result.String() + "…"
}
