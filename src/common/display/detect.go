package display

import (
	"os"
	"strings"

	"golang.org/x/term"
)

// DisplayMode identifies how the process can interact with a user.
type DisplayMode int

const (
	DisplayModeHeadless DisplayMode = iota
	DisplayModeCLI
	DisplayModeTUI
	DisplayModeGUI
)

// DisplayEnv holds the detected terminal and desktop capabilities.
type DisplayEnv struct {
	Mode         DisplayMode
	HasDisplay   bool
	DisplayType  string
	IsTerminal   bool
	IsSSH        bool
	IsMosh       bool
	IsScreen     bool
	TerminalType string
	Cols         int
	Rows         int
}

// DetectDisplayEnv detects the current process display and terminal mode.
func DetectDisplayEnv() DisplayEnv {
	env := DisplayEnv{
		IsTerminal:   term.IsTerminal(int(os.Stdout.Fd())),
		IsSSH:        os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != "",
		IsMosh:       os.Getenv("MOSH") != "" || strings.Contains(os.Getenv("TERM"), "mosh"),
		IsScreen:     os.Getenv("STY") != "" || os.Getenv("TMUX") != "",
		TerminalType: os.Getenv("TERM"),
		DisplayType:  "none",
	}
	if env.IsTerminal {
		env.Cols, env.Rows, _ = term.GetSize(int(os.Stdout.Fd()))
	}
	env.detectPlatformDisplay()
	env.Mode = env.autoDetectDisplayMode()
	return env
}

func (env DisplayEnv) IsDumbTerminal() bool {
	return env.TerminalType == "dumb"
}

func (env DisplayEnv) IsAutoDetectDisplayModeGUI() bool      { return env.Mode == DisplayModeGUI }
func (env DisplayEnv) IsAutoDetectDisplayModeTUI() bool      { return env.Mode == DisplayModeTUI }
func (env DisplayEnv) IsAutoDetectDisplayModeCLI() bool      { return env.Mode == DisplayModeCLI }
func (env DisplayEnv) IsAutoDetectDisplayModeHeadless() bool { return env.Mode == DisplayModeHeadless }

func (env DisplayEnv) autoDetectDisplayMode() DisplayMode {
	if !env.IsTerminal && !env.HasDisplay {
		return DisplayModeHeadless
	}
	if env.IsDumbTerminal() {
		return DisplayModeCLI
	}
	if env.HasDisplay && !env.IsSSH && !env.IsMosh {
		return DisplayModeGUI
	}
	if env.IsTerminal {
		return DisplayModeTUI
	}
	return DisplayModeCLI
}
