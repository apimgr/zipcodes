package output

import (
	"io"
	"os"
	"testing"
)

func TestColorEnabledForPrecedence(t *testing.T) {
	force := true
	if ColorEnabledFor(&force, io.Discard, "1", "dumb") {
		t.Fatal("non-terminal writers must never receive ANSI colors")
	}
	force = false
	if ColorEnabledFor(&force, os.Stdout, "", "xterm") {
		t.Fatal("explicit color disable must override terminal detection")
	}
	if ColorEnabledFor(nil, os.Stdout, "1", "xterm") {
		t.Fatal("non-empty NO_COLOR must disable colors")
	}
	if ColorEnabledFor(nil, io.Discard, "", "xterm") {
		t.Fatal("non-terminal writers must disable colors")
	}
}

func TestColorEnabledSettingForPrecedence(t *testing.T) {
	for _, test := range []struct {
		name        string
		force       *bool
		environment string
		configured  string
		noColor     string
		term        string
		terminal    bool
		want        bool
	}{
		{name: "auto terminal", terminal: true, want: true},
		{name: "no color", terminal: true, noColor: "1"},
		{name: "no color blocks environment", terminal: true, environment: "yes", noColor: "1"},
		{name: "on enables color", terminal: true, configured: "on", want: true},
		{name: "off disables color", terminal: true, configured: "off"},
		{name: "extended truthy value enables color", terminal: true, environment: "enabled", want: true},
		{name: "extended falsey value disables color", terminal: true, environment: "disabled"},
		{name: "environment beats config", terminal: true, environment: "no", configured: "yes"},
		{name: "no color blocks config", terminal: true, configured: "yes", noColor: "1"},
		{name: "dumb beats settings", terminal: true, term: "dumb", environment: "yes", configured: "yes"},
		{name: "config cannot force dumb", terminal: true, term: "dumb", configured: "on"},
		{name: "cli yes can force dumb", terminal: true, term: "dumb", force: boolPointer(true), want: true},
		{name: "no color blocks cli", terminal: true, noColor: "1", force: boolPointer(true)},
		{name: "cli no wins", terminal: true, force: boolPointer(false), environment: "yes", configured: "yes"},
		{name: "pipe wins", terminal: false, force: boolPointer(true), want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ColorEnabledSettingFor(test.force, test.environment, test.configured, test.noColor, test.term, test.terminal); got != test.want {
				t.Fatalf("ColorEnabledSettingFor() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestEmojiEnabledForPrecedence(t *testing.T) {
	for _, test := range []struct {
		name         string
		noColor      string
		terminalType string
		explicit     *bool
		terminal     bool
		want         bool
	}{
		{name: "default", terminal: true, want: true},
		{name: "empty no color", noColor: "", terminal: true, want: true},
		{name: "non-empty no color", noColor: "1", terminal: true, want: false},
		{name: "no color blocks explicit true", noColor: "1", terminal: true, explicit: boolPointer(true)},
		{name: "explicit false disables emojis", terminal: true, explicit: boolPointer(false), want: false},
		{name: "dumb terminal wins", noColor: "", terminalType: "dumb", terminal: true, explicit: boolPointer(true), want: false},
		{name: "non-terminal wins", terminal: false, explicit: boolPointer(true), want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := EmojiEnabledFor(test.noColor, test.terminalType, test.explicit, test.terminal); got != test.want {
				t.Fatalf("EmojiEnabledFor(%q, %q, %v, %t) = %t, want %t", test.noColor, test.terminalType, test.explicit, test.terminal, got, test.want)
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func TestEmojiOverrideParsesProjectEnvironmentValues(t *testing.T) {
	for _, test := range []struct {
		value string
		want  *bool
	}{
		{value: "", want: nil},
		{value: " yes ", want: boolPointer(true)},
		{value: "no", want: boolPointer(false)},
		{value: "invalid", want: nil},
	} {
		got := emojiOverride(test.value)
		if got == nil || test.want == nil {
			if got != nil || test.want != nil {
				t.Errorf("emojiOverride(%q) = %v, want %v", test.value, got, test.want)
			}
			continue
		}
		if *got != *test.want {
			t.Errorf("emojiOverride(%q) = %t, want %t", test.value, *got, *test.want)
		}
	}
}

func TestANSIColorUsesSemanticPaletteIndex(t *testing.T) {
	if got, want := ANSIColor("13", "prompt"), "\x1b[38;5;13mprompt\x1b[0m"; got != want {
		t.Fatalf("ANSIColor() = %q, want %q", got, want)
	}
	if got := ANSIColor("", "plain"); got != "plain" {
		t.Fatalf("ANSIColor() without index = %q", got)
	}
}
