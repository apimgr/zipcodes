package swagger

import (
	"testing"

	"github.com/apimgr/zipcodes/src/common/theme"
)

func TestThemePaletteUsesSharedPalettes(t *testing.T) {
	if got := ThemePalette("light"); got != theme.ThemePaletteLight {
		t.Fatalf("light palette = %#v", got)
	}
	if got := ThemePalette("dark"); got != theme.ThemePaletteDark {
		t.Fatalf("dark palette = %#v", got)
	}
	if got := ThemePalette("auto"); got != theme.ThemePaletteDark {
		t.Fatalf("automatic palette = %#v, want dark default", got)
	}
}
