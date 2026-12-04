package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLIUpdateForPlatform(t *testing.T) {
	discovery := discoveryResponse{}
	discovery.Data.CLIVersions = map[string]cliVersionInfo{
		"linux-amd64": {Version: "1.2.0", SHA256: strings.Repeat("a", 64)},
		"linux-arm64": {Version: "1.2.0", SHA256: "invalid"},
	}
	for _, test := range []struct {
		name    string
		version string
		want    bool
	}{
		{name: "matching platform release", version: "1.1.0", want: true},
		{name: "same version", version: "1.2.0", want: false},
		{name: "no matching platform", version: "1.1.0", want: false},
		{name: "invalid checksum", version: "1.1.0", want: false},
	} {
		goos, goarch := "linux", "amd64"
		if test.name == "no matching platform" {
			goos, goarch = "darwin", "arm64"
		}
		if test.name == "invalid checksum" {
			goarch = "arm64"
		}
		_, got := cliUpdateForPlatform(discovery, goos, goarch, test.version)
		if got != test.want {
			t.Errorf("cliUpdateForPlatform(%q, %q, %q) available = %v, want %v", goos, goarch, test.version, got, test.want)
		}
	}
}

func TestCLIBinaryDownloadUsesVersionedAPIRoute(t *testing.T) {
	got := cliBinaryDownloadURL("https://api.example.test/", "v1", "zipcodes-cli-linux-amd64")
	want := "https://api.example.test/api/v1/cli/binaries/zipcodes-cli-linux-amd64"
	if got != want {
		t.Fatalf("cliBinaryDownloadURL() = %q, want %q", got, want)
	}
}

func TestCLIUpdateChecksumMismatchUsesSelectedLanguage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(path, []byte("new binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := verifyChecksum(path, strings.Repeat("0", 64), "es")
	if err == nil {
		t.Fatalf("verifyChecksum() = %v", err)
	}
	if !strings.HasPrefix(err.Error(), "La suma SHA-256 no coincide: se esperaba "+strings.Repeat("0", 64)+", se obtuvo ") {
		t.Fatalf("checksum mismatch was not localized: %v", err)
	}
}

func TestCLIUpdatePermissionErrorUsesSelectedLanguage(t *testing.T) {
	err := permissionUpdateError("/usr/local/bin/zipcodes-cli", os.ErrPermission, "es")
	want := "No tienes permiso para actualizar /usr/local/bin/zipcodes-cli; pide ayuda al administrador o mueve el binario a una ruta con permisos de escritura."
	if err == nil || err.Error() != want {
		t.Fatalf("Spanish permission error = %v", err)
	}
}

func TestCLIUpdateInstallErrorUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("replacement failed: /private/binary")
	err := permissionUpdateError("/usr/local/bin/zipcodes-cli", cause, "es")
	want := "No se pudo actualizar el binario de CLI /usr/local/bin/zipcodes-cli: se produjo un error subyacente del sistema"
	if err == nil || err.Error() != want || strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("Spanish update install error = %v", err)
	}
}

func TestCLIUpdateStageErrorsUseSelectedLanguageAndKeepCause(t *testing.T) {
	cause := errors.New("disk full: /private/temp")
	err := cliUpdateFailure("es", "update_stage_failed", nil, cause)
	want := "No se pudo preparar la actualización verificada de CLI: se produjo un error subyacente del sistema"
	if err == nil || err.Error() != want || strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("Spanish update stage error = %v", err)
	}
}

func TestCLIRestartErrorUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("exec failed: /private/cli")
	err := cliRestartFailure("es", cause)
	want := "No se pudo reiniciar el CLI actualizado: se produjo un error subyacente del sistema"
	if err == nil || err.Error() != want || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("Spanish CLI restart error = %v, want %q without the system detail", err, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("CLI restart error does not preserve its cause: %v", err)
	}
}

func TestCLIUpdateEventWriteErrorUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("output unavailable")
	err := writeCLIUpdateEvent(failingUpdateEventWriter{err: cause}, "cli.update_forced", map[string]string{"minimum": "2.0.0"}, "es")
	if err == nil || !strings.HasPrefix(err.Error(), "No se pudo registrar el evento de actualización de CLI: ") || !errors.Is(err, cause) {
		t.Fatalf("Spanish update event error = %v", err)
	}
}

type failingUpdateEventWriter struct {
	err error
}

func (writer failingUpdateEventWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

func TestCLIUpdateTempDirUsesPrivateProjectRunPath(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	directory, err := createCLIUpdateTempDir()
	if err != nil {
		t.Fatal(err)
	}
	wantParent := filepath.Join(tempRoot, internalOrg, projectName, "runs")
	if filepath.Dir(directory) != wantParent || filepath.Base(directory) == "" {
		t.Fatalf("update temp directory = %q, want unique child of %q", directory, wantParent)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("update temp directory mode = %04o, want 0700", info.Mode().Perm())
		}
	}
	if runtime.GOOS != "windows" {
		home := t.TempDir()
		t.Setenv("TMPDIR", "")
		t.Setenv("HOME", home)
		directory, err = createCLIUpdateTempDir()
		if err != nil {
			t.Fatal(err)
		}
		wantParent = filepath.Join(home, ".local", "tmp", internalOrg, projectName, "runs")
		if filepath.Dir(directory) != wantParent {
			t.Fatalf("fallback update temp directory = %q, want child of %q", directory, wantParent)
		}
	}
}

func TestCLIUpdateTempDirFailureUsesLocalizedSystemError(t *testing.T) {
	root := t.TempDir()
	blockedRoot := filepath.Join(root, "private-temp-root")
	if err := os.WriteFile(blockedRoot, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blockedRoot)
	_, err := createCLIUpdateTempDir("es")
	want := "No se pudo preparar el directorio privado de actualización de CLI: se produjo un error subyacente del sistema"
	if err == nil || err.Error() != want || strings.Contains(err.Error(), blockedRoot) {
		t.Fatalf("localized temp-directory error = %v; want %q without private path", err, want)
	}
}

func TestValidSHA256(t *testing.T) {
	if !validSHA256(strings.Repeat("a", 64)) {
		t.Fatal("valid SHA-256 was rejected")
	}
	for _, invalid := range []string{"", "abc", strings.Repeat("z", 64), strings.Repeat("a", 63)} {
		if validSHA256(invalid) {
			t.Errorf("invalid SHA-256 %q was accepted", invalid)
		}
	}
}

func TestCLIUpdateInputErrorsUseSelectedLanguage(t *testing.T) {
	for _, test := range []struct {
		name    string
		server  string
		sha256  string
		wantErr string
	}{
		{name: "HTTPS required", server: "http://api.example.test", sha256: strings.Repeat("a", 64), wantErr: "La actualización automática de la CLI requiere una URL HTTPS."},
		{name: "checksum required", server: "https://api.example.test", sha256: "invalid", wantErr: "El servidor publicó una suma SHA-256 no válida para la CLI."},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := updateCLI(nil, test.server, "v1", "", cliVersionInfo{Version: "1.2.0", SHA256: test.sha256}, "1.1.0", "linux", "amd64", "es")
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("updateCLI() error = %v; want %q", err, test.wantErr)
			}
		})
	}
}

func TestCLIUpdateStatusOutput(t *testing.T) {
	discovery := discoveryResponse{}
	discovery.Data.CLIVersions = map[string]cliVersionInfo{"linux-amd64": {Version: "1.2.0", SHA256: strings.Repeat("a", 64)}}
	var output strings.Builder
	if err := reportCLIUpdate(&output, "1.1.0", discovery, "linux", "amd64"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "1.2.0") || !strings.Contains(output.String(), "--update yes") {
		t.Fatalf("update status = %q", output.String())
	}
}
