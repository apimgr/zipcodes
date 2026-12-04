package svcmgr

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPrivilegeConsentUsesDefaultAndLocalizedYes(t *testing.T) {
	oldTTY, oldStdin, oldStderr := serviceElevationTTY, os.Stdin, os.Stderr
	serviceElevationTTY = func() bool { return true }
	t.Cleanup(func() {
		serviceElevationTTY = oldTTY
		os.Stdin, os.Stderr = oldStdin, oldStderr
	})
	for _, test := range []struct {
		language string
		input    string
	}{
		{language: "en", input: "\n"},
		{language: "es", input: "s\n"},
	} {
		stdinRead, stdinWrite, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderrRead, stderrWrite, err := os.Pipe()
		if err != nil {
			_ = stdinRead.Close()
			_ = stdinWrite.Close()
			t.Fatal(err)
		}
		if _, err := stdinWrite.WriteString(test.input); err != nil {
			t.Fatal(err)
		}
		if err := stdinWrite.Close(); err != nil {
			t.Fatal(err)
		}
		os.Stdin, os.Stderr = stdinRead, stderrWrite
		if !confirmPrivilegeRequest(test.language, "--install") {
			t.Errorf("confirmPrivilegeRequest(%q, %q) rejected an affirmative response", test.language, test.input)
		}
		if err := stderrWrite.Close(); err != nil {
			t.Fatal(err)
		}
		prompt, err := io.ReadAll(stderrRead)
		if err != nil {
			t.Fatal(err)
		}
		if len(prompt) == 0 {
			t.Errorf("confirmPrivilegeRequest(%q) did not display a prompt", test.language)
		}
		for _, file := range []*os.File{stdinRead, stderrRead} {
			if err := file.Close(); err != nil {
				t.Errorf("close prompt test pipe: %v", err)
			}
		}
	}
}

func TestServicePrivilegeFallbackUsesUserServiceOnlyWhenAvailable(t *testing.T) {
	oldElevated := serviceElevationElevated
	oldCan := serviceElevationCan
	oldTTY := serviceElevationTTY
	oldGUI := serviceElevationGUI
	oldManager := detectServiceManager
	oldExists := servicePathExists
	t.Cleanup(func() {
		serviceElevationElevated = oldElevated
		serviceElevationCan = oldCan
		serviceElevationTTY = oldTTY
		serviceElevationGUI = oldGUI
		detectServiceManager = oldManager
		servicePathExists = oldExists
	})
	serviceElevationElevated = func() bool { return false }
	serviceElevationCan = func() bool { return false }
	serviceElevationTTY = func() bool { return false }
	serviceElevationGUI = func() bool { return false }
	detectServiceManager = func() ServiceType { return ServiceSystemd }
	servicePathExists = func(string) bool { return true }

	handled, err := HandleServiceElevation("--install", "en", []string{"zipcodes", "--service", "--install"})
	if handled || err != nil {
		t.Fatalf("install without elevation = (%t, %v), want user-service dispatch", handled, err)
	}

	handled, err = HandleServiceElevation("start", "en", []string{"zipcodes", "--service", "start"})
	if handled || err != nil {
		t.Fatalf("start with installed user service = (%t, %v), want user-service dispatch", handled, err)
	}
}

func TestServicePrivilegeFallbackRejectsSystemOnlyManager(t *testing.T) {
	oldElevated := serviceElevationElevated
	oldCan := serviceElevationCan
	oldTTY := serviceElevationTTY
	oldGUI := serviceElevationGUI
	oldManager := detectServiceManager
	oldExists := servicePathExists
	t.Cleanup(func() {
		serviceElevationElevated = oldElevated
		serviceElevationCan = oldCan
		serviceElevationTTY = oldTTY
		serviceElevationGUI = oldGUI
		detectServiceManager = oldManager
		servicePathExists = oldExists
	})
	serviceElevationElevated = func() bool { return false }
	serviceElevationCan = func() bool { return false }
	serviceElevationTTY = func() bool { return false }
	serviceElevationGUI = func() bool { return false }
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	servicePathExists = func(path string) bool { return strings.Contains(path, "/etc/init.d/") }

	handled, err := HandleServiceElevation("start", "en", []string{"zipcodes", "--service", "start"})
	if !handled || err == nil || !strings.Contains(err.Error(), "administrator privileges") {
		t.Fatalf("system-only operation without elevation = (%t, %v), want informative error", handled, err)
	}
}

func TestServiceElevationRelaunchesOnlyAfterConsentWithOriginalArguments(t *testing.T) {
	oldElevated := serviceElevationElevated
	oldCan := serviceElevationCan
	oldTTY := serviceElevationTTY
	oldGUI := serviceElevationGUI
	oldRun := serviceElevationRun
	oldManager := detectServiceManager
	oldExists := servicePathExists
	oldStdin, oldStderr := os.Stdin, os.Stderr
	t.Cleanup(func() {
		serviceElevationElevated = oldElevated
		serviceElevationCan = oldCan
		serviceElevationTTY = oldTTY
		serviceElevationGUI = oldGUI
		serviceElevationRun = oldRun
		detectServiceManager = oldManager
		servicePathExists = oldExists
		os.Stdin, os.Stderr = oldStdin, oldStderr
	})
	serviceElevationElevated = func() bool { return false }
	serviceElevationCan = func() bool { return true }
	serviceElevationTTY = func() bool { return true }
	serviceElevationGUI = func() bool { return false }
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	servicePathExists = func(path string) bool { return strings.Contains(path, "/etc/init.d/") }

	input, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	output, outputWriter, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		_ = inputWriter.Close()
		t.Fatal(err)
	}
	if _, err := inputWriter.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	if err := inputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stderr = input, outputWriter

	want := []string{"zipcodes", "--service", "restart", "--data", "/var/lib/zipcodes"}
	var got []string
	serviceElevationRun = func(args []string, language string) error {
		if language != "fr" {
			t.Errorf("elevated command language = %q, want fr", language)
		}
		got = append([]string(nil), args...)
		return nil
	}
	handled, err := HandleServiceElevation("restart", "fr", want)
	if !handled || err != nil {
		t.Fatalf("service restart dispatch = (%t, %v), want elevated relaunch", handled, err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	wantRelaunch := append([]string{executable}, want[1:]...)
	if !reflect.DeepEqual(got, wantRelaunch) {
		t.Fatalf("elevated argv = %q, want %q", got, wantRelaunch)
	}
	if err := outputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(output); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServiceElevationDeclineDoesNotRelaunch(t *testing.T) {
	oldElevated := serviceElevationElevated
	oldCan := serviceElevationCan
	oldTTY := serviceElevationTTY
	oldGUI := serviceElevationGUI
	oldRun := serviceElevationRun
	oldManager := detectServiceManager
	oldExists := servicePathExists
	oldStdin, oldStderr := os.Stdin, os.Stderr
	t.Cleanup(func() {
		serviceElevationElevated = oldElevated
		serviceElevationCan = oldCan
		serviceElevationTTY = oldTTY
		serviceElevationGUI = oldGUI
		serviceElevationRun = oldRun
		detectServiceManager = oldManager
		servicePathExists = oldExists
		os.Stdin, os.Stderr = oldStdin, oldStderr
	})
	serviceElevationElevated = func() bool { return false }
	serviceElevationCan = func() bool { return true }
	serviceElevationTTY = func() bool { return true }
	serviceElevationGUI = func() bool { return false }
	detectServiceManager = func() ServiceType { return ServiceOpenRC }
	servicePathExists = func(path string) bool { return strings.Contains(path, "/etc/init.d/") }

	input, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	output, outputWriter, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		_ = inputWriter.Close()
		t.Fatal(err)
	}
	if _, err := inputWriter.WriteString("n\n"); err != nil {
		t.Fatal(err)
	}
	if err := inputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stderr = input, outputWriter
	relaunched := false
	serviceElevationRun = func([]string, string) error {
		relaunched = true
		return nil
	}
	handled, err := HandleServiceElevation("stop", "en", []string{"zipcodes", "--service", "stop"})
	if !handled || err == nil || relaunched {
		t.Fatalf("declined elevation = (%t, %v), relaunched=%t; want handled error without relaunch", handled, err, relaunched)
	}
	if err := outputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(output); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}
