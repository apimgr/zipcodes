package app

import (
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/svcmgr"
)

func TestUninstallPathsUseInstalledDefaultsUnlessOverridden(t *testing.T) {
	defaults := svcmgr.UninstallPaths{
		Config: "/etc/apimgr/zipcodes",
		Data:   "/var/lib/apimgr/zipcodes",
		Cache:  "/var/cache/apimgr/zipcodes",
		Logs:   "/var/log/apimgr/zipcodes",
		Backup: "/mnt/Backups/apimgr/zipcodes",
		PID:    "/var/run/apimgr/zipcodes/zipcodes.pid",
	}
	options := config.RuntimeOptions{
		Service:   "--uninstall",
		ConfigDir: "/config/zipcodes",
		DataDir:   "/data/zipcodes",
	}
	if got := uninstallPathsForOptions(options, defaults); got != defaults {
		t.Fatalf("implicit runtime paths replaced installed paths: got %+v, want %+v", got, defaults)
	}

	options.ConfigDirProvided = true
	options.DataDirProvided = true
	want := defaults
	want.Config = options.ConfigDir
	want.Data = options.DataDir
	if got := uninstallPathsForOptions(options, defaults); got != want {
		t.Fatalf("explicit path overrides = %+v, want %+v", got, want)
	}

	options.Service = "--help"
	if got := uninstallPathsForOptions(options, defaults); got != defaults {
		t.Fatalf("help path resolution = %+v, want defaults %+v", got, defaults)
	}
}
