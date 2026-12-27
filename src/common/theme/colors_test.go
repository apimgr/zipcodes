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

func TestGetTerminalPaletteResolvesSystemFromColorFGBG(t *testing.T) {
	tests := []struct {
		name      string
		colorFGBG string
		want      TerminalPalette
	}{
		{name: "dark background", colorFGBG: "15;6", want: TerminalPaletteDark},
		{name: "light background", colorFGBG: "0;7", want: TerminalPaletteLight},
		{name: "upper light boundary", colorFGBG: "0;15", want: TerminalPaletteLight},
		{name: "missing value defaults dark", want: TerminalPaletteDark},
		{name: "malformed value defaults dark", colorFGBG: "0;bright", want: TerminalPaletteDark},
		{name: "out of range defaults dark", colorFGBG: "0;16", want: TerminalPaletteDark},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("COLORFGBG", test.colorFGBG)
			if got := GetTerminalPalette("system"); got != test.want {
				t.Fatalf("system terminal palette for COLORFGBG=%q = %#v, want %#v", test.colorFGBG, got, test.want)
			}
		})
	}
}
