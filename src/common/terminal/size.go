package terminal

import (
	"os"

	"golang.org/x/term"
)

// SizeMode describes the layout available in a terminal window.
type SizeMode int

const (
	SizeModeMicro SizeMode = iota
	SizeModeMinimal
	SizeModeCompact
	SizeModeStandard
	SizeModeWide
	SizeModeUltrawide
	SizeModeMassive
)

// TerminalSize contains terminal dimensions and their responsive layout mode.
type TerminalSize struct {
	Cols int
	Rows int
	Mode SizeMode
}

// GetTerminalSize reads the current process terminal dimensions.
func GetTerminalSize() TerminalSize {
	cols, rows, _ := term.GetSize(int(os.Stdout.Fd()))
	return ForDimensions(cols, rows)
}

// ForDimensions applies project defaults and classifies explicit dimensions.
func ForDimensions(cols, rows int) TerminalSize {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return TerminalSize{Cols: cols, Rows: rows, Mode: calculateMode(cols, rows)}
}

func calculateMode(cols, rows int) SizeMode {
	switch {
	case cols < 40 || rows < 10:
		return SizeModeMicro
	case cols < 60 || rows < 16:
		return SizeModeMinimal
	case cols < 80 || rows < 24:
		return SizeModeCompact
	case cols < 120 || rows < 40:
		return SizeModeStandard
	case cols < 200 || rows < 60:
		return SizeModeWide
	case cols < 400 || rows < 80:
		return SizeModeUltrawide
	default:
		return SizeModeMassive
	}
}

// ShowASCIIArt reports whether the layout has room for decorative art.
func (mode SizeMode) ShowASCIIArt() bool { return mode >= SizeModeStandard }

// ShowBorders reports whether the layout can afford bordered panels.
func (mode SizeMode) ShowBorders() bool { return mode >= SizeModeCompact }

// ShowSidebar reports whether the layout can afford a sidebar.
func (mode SizeMode) ShowSidebar() bool { return mode >= SizeModeWide }

// ShowIcons reports whether the layout can afford icon labels.
func (mode SizeMode) ShowIcons() bool { return mode >= SizeModeMinimal }

// MaxTableColumns returns a conservative column count for the current mode.
func (mode SizeMode) MaxTableColumns() int {
	switch mode {
	case SizeModeMicro:
		return 2
	case SizeModeMinimal:
		return 3
	case SizeModeCompact:
		return 4
	case SizeModeStandard:
		return 6
	case SizeModeWide:
		return 8
	case SizeModeUltrawide:
		return 12
	default:
		return 20
	}
}
