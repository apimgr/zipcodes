package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestPGPMaintenanceHelpUsesSelectedLanguage(t *testing.T) {
	output := captureStdout(t, func() {
		if err := HandlePGPMaintenance([]string{"--help"}, "", "", "es"); err != nil {
			t.Fatalf("show PGP help: %v", err)
		}
	})
	if !strings.Contains(output, "Mantenimiento de claves OpenPGP") || strings.Contains(output, `\\n`) {
		t.Fatalf("Spanish PGP help = %q", output)
	}
}

func TestPGPOperationalErrorsUseSelectedLanguageAndRetainCause(t *testing.T) {
	missingPublicKey := filepath.Join(t.TempDir(), "missing-public-key.asc")
	err := runPGPAction([]string{"export", "public"}, filepath.Dir(missingPublicKey), nil, nil, &config.ServerConfig{}, "es")
	if err == nil {
		t.Fatal("exporting a missing public key succeeded")
	}
	if !strings.Contains(err.Error(), "La operación PGP solicitada no se pudo completar") {
		t.Fatalf("Spanish PGP operation error = %q", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PGP operation error does not retain the filesystem cause: %v", err)
	}
}
