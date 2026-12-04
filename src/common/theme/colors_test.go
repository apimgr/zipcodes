package theme

import "testing"

func TestGetTerminalPalette(t *testing.T) {
	if got := GetTerminalPalette("dark"); got != TerminalPaletteDark {
		t.Fatalf("dark terminal palette = %#v", got)
	}
	if got := GetTerminalPalette("light"); got != TerminalPaletteLight {
		t.Fatalf("light terminal palette = %#v", got)
	}
	if got := GetTerminalPalette("auto"); got != TerminalPaletteDark {
		t.Fatalf("auto terminal palette = %#v, want dark default", got)
	}
}
