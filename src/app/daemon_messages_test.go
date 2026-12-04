package app

import (
	"strings"
	"testing"
)

func TestDaemonMessagesUseSelectedLanguage(t *testing.T) {
	if got := daemonStartedMessage("es", 123); !strings.Contains(got, "123") || !strings.Contains(strings.ToLower(got), "demonio") {
		t.Errorf("Spanish daemon-started message = %q", got)
	}
	warning, hint := windowsDaemonMessages("es")
	if !strings.Contains(warning, "Windows") || !strings.Contains(hint, "--service --install") {
		t.Fatalf("Spanish Windows daemon messages = %q / %q", warning, hint)
	}
}
