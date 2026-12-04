package app

import (
	"strings"
	"testing"
)

func TestLocalizedSecurityHelpUsesRenderedLineBreaks(t *testing.T) {
	output := captureStdout(t, func() {
		if err := HandleSecurityMaintenance([]string{"--help"}, "", "", "es"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(output, "seguridad:\n\nlist [--status STATUS]") {
		t.Fatalf("security help did not render line breaks: %q", output)
	}
}
