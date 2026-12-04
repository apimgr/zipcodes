package display

import "testing"

func TestAutoDetectDisplayMode(t *testing.T) {
	for _, test := range []struct {
		name string
		env  DisplayEnv
		want DisplayMode
	}{
		{name: "headless", env: DisplayEnv{}, want: DisplayModeHeadless},
		{name: "plain output", env: DisplayEnv{TerminalType: "dumb"}, want: DisplayModeHeadless},
		{name: "dumb terminal", env: DisplayEnv{IsTerminal: true, TerminalType: "dumb"}, want: DisplayModeCLI},
		{name: "interactive terminal", env: DisplayEnv{IsTerminal: true}, want: DisplayModeTUI},
		{name: "desktop display", env: DisplayEnv{HasDisplay: true}, want: DisplayModeGUI},
		{name: "remote desktop session", env: DisplayEnv{HasDisplay: true, IsSSH: true}, want: DisplayModeCLI},
		{name: "remote interactive terminal", env: DisplayEnv{HasDisplay: true, IsSSH: true, IsTerminal: true}, want: DisplayModeTUI},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.env.autoDetectDisplayMode(); got != test.want {
				t.Fatalf("autoDetectDisplayMode() = %d, want %d", got, test.want)
			}
		})
	}
}

func TestDisplayModeHelpers(t *testing.T) {
	env := DisplayEnv{Mode: DisplayModeTUI, TerminalType: "dumb"}
	if !env.IsDumbTerminal() || !env.IsAutoDetectDisplayModeTUI() {
		t.Fatal("display environment helpers returned an unexpected result")
	}
	if env.IsAutoDetectDisplayModeGUI() || env.IsAutoDetectDisplayModeCLI() || env.IsAutoDetectDisplayModeHeadless() {
		t.Fatal("display mode helpers reported mutually exclusive modes")
	}
}
