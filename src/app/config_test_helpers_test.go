package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func writeCurrentConfigFixture(t *testing.T, path, contents string) {
	t.Helper()
	if filepath.Base(path) == "server.yml" && !strings.Contains(contents, "template_version:") {
		marker := "  template_version: \"" + config.TemplateVersion + "\"\n"
		switch {
		case strings.HasPrefix(contents, "server:\n"):
			contents = strings.Replace(contents, "server:\n", "server:\n"+marker, 1)
		case strings.HasPrefix(contents, "server: {}\n"):
			contents = strings.Replace(contents, "server: {}\n", "server:\n"+marker, 1)
		default:
			contents = "server:\n" + marker + contents
		}
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
