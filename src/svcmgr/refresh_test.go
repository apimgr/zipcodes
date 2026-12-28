package svcmgr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRefreshInstalledScriptDefinitionsOnlyUpdatesCanonicalFiles(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(name string, args ...string) error {
		t.Fatalf("file-backed manager unexpectedly ran %s %v", name, args)
		return nil
	}
	for _, test := range []struct {
		name    string
		manager ServiceType
		path    string
		content string
	}{
		{name: "openrc", manager: ServiceOpenRC, path: "/etc/init.d/zipcodes", content: openRCServiceContent("/var/lib/apimgr/zipcodes")},
		{name: "sysv", manager: ServiceSysV, path: "/etc/init.d/zipcodes", content: sysVServiceContent()},
		{name: "bsd", manager: ServiceBSDRC, path: "/usr/local/etc/rc.d/zipcodes", content: bsdRCServiceContent()},
	} {
		t.Run(test.name, func(t *testing.T) {
			detectServiceManager = func() ServiceType { return test.manager }
			path := rootedPath(test.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("stale service definition\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := RefreshInstalledService(SystemdInstallPaths{DataDir: "/var/lib/apimgr/zipcodes"}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.content {
				t.Fatal("service file does not match generated content")
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("service file mode = %04o, want 0755", info.Mode().Perm())
			}
			if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRefreshInstalledScriptDefinitionsIgnoreMissingAndSymlinkedFiles(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(string, ...string) error {
		t.Fatal("script-only manager unexpectedly ran a command")
		return nil
	}
	missing := rootedPath("/etc/init.d/zipcodes")
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing service file was created: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(missing), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "operator-init")
	if err := os.WriteFile(target, []byte("operator managed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, missing); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "operator managed\n" {
		t.Fatalf("symlink target changed: %q", got)
	}
}

func TestRefreshInstalledRunitDefinitionDoesNotRelinkOrRestart(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceRunit }
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(name string, args ...string) error {
		t.Fatalf("runit refresh unexpectedly ran %s %v", name, args)
		return nil
	}
	serviceDir := rootedPath("/etc/sv/zipcodes")
	linkPath := rootedPath("/var/service/zipcodes")
	if err := os.MkdirAll(filepath.Join(serviceDir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(serviceDir, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, path := range []string{filepath.Join(serviceDir, "run"), filepath.Join(serviceDir, "log", "run")} {
		if err := os.WriteFile(path, []byte("stale\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	run, logRun := runitServiceContents()
	for path, want := range map[string]string{filepath.Join(serviceDir, "run"): run, filepath.Join(serviceDir, "log", "run"): logRun} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s does not match generated content", path)
		}
	}
	gotTarget, err := os.Readlink(linkPath)
	if err != nil || gotTarget != serviceDir {
		t.Fatalf("runit service link changed: target=%q err=%v", gotTarget, err)
	}
}

func TestRefreshInstalledLaunchdDefinitionWithoutReload(t *testing.T) {
	oldRoot, oldManager, oldEUID, oldRun := installRoot, detectServiceManager, serviceEUID, serviceCommandRun
	t.Cleanup(func() {
		installRoot, detectServiceManager, serviceEUID, serviceCommandRun = oldRoot, oldManager, oldEUID, oldRun
	})
	installRoot = t.TempDir()
	detectServiceManager = func() ServiceType { return ServiceLaunchd }
	serviceEUID = func() int { return 0 }
	serviceCommandRun = func(name string, args ...string) error {
		t.Fatalf("launchd refresh unexpectedly ran %s %v", name, args)
		return nil
	}
	path := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale plist\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshInstalledService(SystemdInstallPaths{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != launchdServiceContent() {
		t.Fatal("launchd plist does not match generated content")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("launchd plist mode = %04o, want 0644", info.Mode().Perm())
	}
}
