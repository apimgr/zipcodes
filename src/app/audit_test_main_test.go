package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
)

var testAuditLogDirectory string

func TestMain(m *testing.M) {
	base := filepath.Join(os.TempDir(), paths.OrgName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		panic(err)
	}
	directory, err := os.MkdirTemp(base, "zipcodes-audit-")
	if err != nil {
		panic(err)
	}
	testAuditLogDirectory = directory
	manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
		"audit":  {Filename: "audit.log", Format: "json", Enabled: true},
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		_ = os.RemoveAll(directory)
		panic(err)
	}
	code := m.Run()
	if err := manager.Close(); err != nil && code == 0 {
		code = 1
	}
	if err := os.RemoveAll(directory); err != nil && code == 0 {
		code = 1
	}
	os.Exit(code)
}
