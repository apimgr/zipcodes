package tui

import "github.com/apimgr/zipcodes/src/common/terminal"

// LayoutConfig carries responsive behavior for one terminal size mode.
type LayoutConfig struct {
	ShowBorders    bool
	ShowHeader     bool
	ShowFooter     bool
	ShowSidebar    bool
	SidebarWidth   int
	MaxColumns     int
	TruncateAt     int
	UseAbbrev      bool
	VerticalScroll bool
	MultiPane      bool
	TileLayout     bool
}

// GetLayoutConfig maps shared terminal modes to compact client layouts.
func GetLayoutConfig(mode terminal.SizeMode) LayoutConfig {
	config := LayoutConfig{
		ShowBorders:    mode.ShowBorders(),
		ShowHeader:     mode != terminal.SizeModeMicro,
		ShowFooter:     mode != terminal.SizeModeMicro,
		ShowSidebar:    mode.ShowSidebar(),
		MaxColumns:     mode.MaxTableColumns(),
		VerticalScroll: mode <= terminal.SizeModeWide,
	}
	switch mode {
	case terminal.SizeModeMicro:
		config.TruncateAt = 30
		config.UseAbbrev = true
	case terminal.SizeModeMinimal:
		config.TruncateAt = 40
		config.UseAbbrev = true
	case terminal.SizeModeCompact:
		config.TruncateAt = 60
	case terminal.SizeModeStandard:
		config.TruncateAt = 80
	case terminal.SizeModeWide:
		config.SidebarWidth = 30
		config.TruncateAt = 120
	case terminal.SizeModeUltrawide:
		config.SidebarWidth = 40
		config.TruncateAt = 200
		config.VerticalScroll = false
		config.MultiPane = true
	case terminal.SizeModeMassive:
		config.SidebarWidth = 50
		config.TruncateAt = 0
		config.VerticalScroll = false
		config.MultiPane = true
		config.TileLayout = true
	}
	return config
}
