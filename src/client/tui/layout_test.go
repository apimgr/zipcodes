package tui

import (
	"testing"

	"github.com/apimgr/zipcodes/src/common/terminal"
)

func TestGetLayoutConfigForTerminalModes(t *testing.T) {
	for _, test := range []struct {
		name           string
		mode           terminal.SizeMode
		wantBorders    bool
		wantHeader     bool
		wantFooter     bool
		wantScroll     bool
		wantMultiPane  bool
		wantTileLayout bool
	}{
		{name: "micro", mode: terminal.SizeModeMicro, wantScroll: true},
		{name: "minimal", mode: terminal.SizeModeMinimal, wantHeader: true, wantFooter: true, wantScroll: true},
		{name: "compact", mode: terminal.SizeModeCompact, wantBorders: true, wantHeader: true, wantFooter: true, wantScroll: true},
		{name: "standard", mode: terminal.SizeModeStandard, wantBorders: true, wantHeader: true, wantFooter: true, wantScroll: true},
		{name: "wide", mode: terminal.SizeModeWide, wantBorders: true, wantHeader: true, wantFooter: true, wantScroll: true},
		{name: "ultrawide", mode: terminal.SizeModeUltrawide, wantBorders: true, wantHeader: true, wantFooter: true, wantMultiPane: true},
		{name: "massive", mode: terminal.SizeModeMassive, wantBorders: true, wantHeader: true, wantFooter: true, wantMultiPane: true, wantTileLayout: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := GetLayoutConfig(test.mode)
			if got.ShowBorders != test.wantBorders || got.ShowHeader != test.wantHeader || got.ShowFooter != test.wantFooter || got.VerticalScroll != test.wantScroll || got.MultiPane != test.wantMultiPane || got.TileLayout != test.wantTileLayout {
				t.Fatalf("GetLayoutConfig(%v) = %#v", test.mode, got)
			}
			if got.MaxColumns != test.mode.MaxTableColumns() {
				t.Fatalf("mode %v max columns = %d", test.mode, got.MaxColumns)
			}
		})
	}
}
