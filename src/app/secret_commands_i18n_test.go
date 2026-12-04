package app

import (
	"strings"
	"testing"
)

func TestSecretMaintenanceHelpAndUsageUseSelectedLanguage(t *testing.T) {
	output := captureStdout(t, func() {
		if err := HandleSecretMaintenance([]string{"--help"}, "", "", "es"); err != nil {
			t.Fatalf("show secret help: %v", err)
		}
	})
	if !strings.Contains(output, "Comandos de mantenimiento de secretos") || !strings.Contains(output, "Rotar el secreto") {
		t.Fatalf("Spanish secret help = %q", output)
	}

	err := HandleSecretMaintenance([]string{"invalid"}, "", "", "es")
	if err == nil || !strings.HasPrefix(err.Error(), "Uso:") {
		t.Fatalf("Spanish secret usage error = %v", err)
	}
}
