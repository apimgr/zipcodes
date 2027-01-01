package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	clientcommand "github.com/apimgr/zipcodes/src/client/command"
	clientgui "github.com/apimgr/zipcodes/src/client/gui"
	clienttui "github.com/apimgr/zipcodes/src/client/tui"
	"github.com/apimgr/zipcodes/src/common/display"
	"github.com/apimgr/zipcodes/src/common/i18n"
	shellcmd "github.com/apimgr/zipcodes/src/shell"
	"gopkg.in/yaml.v3"
)

func TestClientWindowTitlesUseSelectedLanguage(t *testing.T) {
	if got := clientWindowTitle("es", "setup"); got != "Configuración de Zipcodes CLI" {
		t.Fatalf("Spanish setup window title = %q", got)
	}
	if got, want := clientWindowTitle("es", "menu"), i18n.T("es", "client.menu.title", nil); got != want {
		t.Fatalf("Spanish main window title = %q, want translated key %q", got, want)
	}
}

func TestRunRejectsUndocumentedThemeFlag(t *testing.T) {
	var stdout, stderr strings.Builder
	err := run([]string{"--theme", "light", "--version"}, &stdout, &stderr)
	want := i18n.T("en", "client.messages.invalid_arguments", nil)
	if err == nil || err.Error() != want || cliExitCode(err) != 2 {
		t.Fatalf("undocumented --theme flag error = %v, want exit 2 and %q", err, want)
	}
}

func TestClientFlagDefinitionsMatchHelpAndCompletion(t *testing.T) {
	var help, stderr strings.Builder
	if err := run([]string{"--help"}, &help, &stderr); err != nil {
		t.Fatalf("client help error = %v; stderr=%s", err, stderr.String())
	}
	line := "zipcodes-cli --"
	var completion, completionError strings.Builder
	if handled, code := shellcmd.Handle([]string{"--shell", "__complete", line, strconv.Itoa(len(line)), "bash"}, "zipcodes-cli", "en", &completion, &completionError); !handled || code != 0 || completionError.Len() != 0 {
		t.Fatalf("client completion result: handled=%t code=%d stderr=%q", handled, code, completionError.String())
	}
	for _, definition := range clientcommand.FlagDefinitions() {
		if !strings.Contains(completion.String(), "--"+definition.Name+"\n") {
			t.Errorf("completion omitted defined flag --%s: %q", definition.Name, completion.String())
		}
		if !strings.Contains(help.String(), "--"+definition.Name) && !strings.Contains(help.String(), "-"+definition.Name) {
			t.Errorf("help omitted defined flag --%s: %q", definition.Name, help.String())
		}
	}
}

func TestGUIUnavailableMessagesOmitInternalIdentifier(t *testing.T) {
	for _, language := range []string{"en", "es", "fr", "de", "it", "ar"} {
		for _, key := range []string{"gui_no_display", "gui_remote_session", "gui_build_unavailable"} {
			message := i18n.T(language, "client.messages."+key, nil)
			if strings.Contains(message, "gui_unavailable") {
				t.Errorf("%s %s message contains internal identifier: %q", language, key, message)
			}
		}
	}
}

func TestSetupCancellationUsesSelectedLanguage(t *testing.T) {
	for name, cause := range map[string]error{
		"GUI": clientgui.ErrSetupCancelled,
		"TUI": clienttui.ErrSetupCancelled,
	} {
		t.Run(name, func(t *testing.T) {
			err := localizeSetupError(cause, "es")
			if err == nil || err.Error() != i18n.T("es", "client.setup.cancel", nil) {
				t.Fatalf("localized setup cancellation = %v", err)
			}
		})
	}
}

func TestTUISetupRuntimeFailureUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("terminal read failed: /private/tty")
	err := localizeTUIRuntimeError(cause, "es")
	if err == nil || err.Error() != "No se pudo leer la entrada: se produjo un error subyacente del sistema" {
		t.Fatalf("Spanish TUI setup runtime error = %v", err)
	}
	if strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("TUI setup runtime error exposed or lost its cause: %v", err)
	}

	localized := localizedClientFailure("es", "server_test_failed", cause)
	if got := localizeTUIRuntimeError(localized, "es"); got != localized {
		t.Fatalf("localized setup check error was wrapped again: %v", got)
	}
	if got := localizeTUIRuntimeError(clienttui.ErrSetupCancelled, "es"); !errors.Is(got, clienttui.ErrSetupCancelled) {
		t.Fatalf("setup cancellation was replaced: %v", got)
	}
}

func TestGUIRuntimeFailureUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("display provider failed: /private/graphics-device")
	err := localizeGUIRuntimeError(cause, "es")
	if err == nil || err.Error() != i18n.T("es", "client.messages.system_error", nil) {
		t.Fatalf("localized GUI runtime error = %v", err)
	}
	if strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("GUI runtime error exposed or lost its cause: %v", err)
	}
	if got := localizeGUIRuntimeError(clientgui.ErrSetupCancelled, "es"); !errors.Is(got, clientgui.ErrSetupCancelled) {
		t.Fatalf("GUI cancellation was replaced: %v", got)
	}
}

func TestCLIStartupFailureUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := errors.New("permission denied: /private/config")
	err := localizedClientFailure("es", "config_create_failed", cause)
	if err == nil || err.Error() != "No se pudo crear la configuración del CLI: se produjo un error subyacente del sistema" || strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("Spanish CLI config error = %v", err)
	}
}

func TestInvalidServerSettingsFailureUsesSelectedLanguageAndHidesCause(t *testing.T) {
	cause := errors.New("invalid duration from /private/config")
	err := localizedServerSettingsFailure("fr", cause)
	if got, want := err.Error(), i18n.T("fr", "client.messages.invalid_server_settings", nil); got != want {
		t.Fatalf("localized server settings error = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("server settings error exposed or lost its cause: %v", err)
	}
}

func TestStartOnLoginErrorIsLocalizedAndRetainsSentinel(t *testing.T) {
	cause := errors.New("permission denied: /private/login-entry")
	err := startOnLoginError{
		message: i18n.T("es", "client.messages.login_startup_update_failed", map[string]any{"error": clientCauseMessage("es", cause)}),
		cause:   cause,
	}
	if err.Error() != "No se pudo actualizar la configuración de inicio automático de sesión: se produjo un error subyacente del sistema" || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("Spanish login-startup error = %v", err)
	}
	if !errors.Is(err, clientgui.ErrStartOnLoginFailed) || !errors.Is(err, cause) {
		t.Fatalf("login-startup error did not retain sentinel and cause: %v", err)
	}
}

func TestTUISetupInvalidTokenUsesSelectedLanguageAndKeepsCause(t *testing.T) {
	cause := withCLIExitCode(77, errInvalidAPIToken)
	err := localizeSetupCheckError(cause, "es")
	if err == nil || err.Error() != i18n.T("es", "client.messages.invalid_api_token", nil) {
		t.Fatalf("Spanish TUI invalid-token error = %v", err)
	}
	if !errors.Is(err, errInvalidAPIToken) {
		t.Fatalf("localized TUI invalid-token error lost its sentinel: %v", err)
	}
}

func TestSetupChoiceValidationUsesSelectedLanguage(t *testing.T) {
	_, err := promptSetupChoice(bufio.NewReader(strings.NewReader("maybe\n")), io.Discard, "Guardar", false, "es")
	if err == nil || err.Error() != "Responde sí o no." {
		t.Fatalf("Spanish setup choice error = %v", err)
	}
}

func TestClientInputReadErrorsUseSelectedLanguageAndKeepCause(t *testing.T) {
	cause := errors.New("terminal input failed: /private/device")
	reader := failingClientInputReader{err: cause}
	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "setup server prompt",
			run: func() error {
				_, err := runServerSetupWizard(reader, io.Discard, &cliConfig{}, filepath.Join(t.TempDir(), "cli.yml"), "es")
				return err
			},
		},
		{
			name: "setup choice prompt",
			run: func() error {
				_, err := promptSetupChoice(reader, io.Discard, "Guardar", true, "es")
				return err
			},
		},
		{
			name: "line TUI",
			run: func() error {
				return runLineTUIWithToken(nil, "", "", reader, io.Discard, "dark", "", clientPreferences{language: "es"})
			},
		},
	}
	want := "No se pudo leer la entrada: se produjo un error subyacente del sistema"
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.run()
			if err == nil || err.Error() != want || strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("Spanish input error = %v, want %q without the system detail", err, want)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("input error does not preserve its cause: %v", err)
			}
		})
	}
}

type failingClientInputReader struct {
	err error
}

func (reader failingClientInputReader) Read([]byte) (int, error) {
	return 0, reader.err
}

func TestRunLookupAndSaveServer(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v2"}}}`)
			return
		}
		if r.URL.Path != "/api/v2/zipcodes/90210" {
			t.Errorf("request path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","latitude":34.09,"longitude":-118.41,"timezone":"America/Los_Angeles","area_codes":["310"]}}`)
	}))
	defer server.Close()

	var stdout, stderr strings.Builder
	if err := run([]string{"--server", server.URL, "--format", "json", "lookup", "90210"}, &stdout, &stderr); err != nil {
		t.Fatalf("run() error = %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"city": "Beverly Hills"`) || !strings.Contains(stdout.String(), `"state": "CA"`) || !strings.Contains(stdout.String(), "310") {
		t.Fatalf("lookup output = %q", stdout.String())
	}
	configPath := filepath.Join(configRoot, internalOrg, projectName, "cli.yml")
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("saved config: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("config permissions = %o, want 600", info.Mode().Perm())
	}
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	for _, setting := range []string{
		"api_version: v1", "timeout: 30s", "retry: 3", "retry_delay: 1s",
		"lang: auto", "log:",
		"pager: auto", "quiet: false", "verbose: false", "enabled: true",
		"theme: dark", "mouse: true", "unicode: true", "level: warn",
		"rotate: weekly,50MB", "keep: none", "ttl: 5m", "max_size: 100MB",
	} {
		if !strings.Contains(string(configData), setting) {
			t.Errorf("generated config does not include %q:\n%s", setting, configData)
		}
	}
	var savedConfig cliConfig
	if err := yaml.Unmarshal(configData, &savedConfig); err != nil {
		t.Fatalf("parse generated config: %v", err)
	}
	if limit, err := configuredSearchLimit(savedConfig.Defaults["limit"]); err != nil || limit != defaultSearchLimit {
		t.Fatalf("generated default search limit = %d, %v; want %d", limit, err, defaultSearchLimit)
	}
	if strings.Contains(string(configData), "\ntheme:\n") || !strings.Contains(string(configData), "\n    theme: dark") {
		t.Errorf("generated config must store the terminal theme only as tui.theme:\n%s", configData)
	}
}

func TestRunBareSearchArgumentsUseSearchRoute(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		query  string
		limit  string
		config string
	}{
		{name: "text", args: []string{"Beverly", "Hills"}, query: "Beverly Hills", limit: "20"},
		{name: "numeric", args: []string{"90210"}, query: "90210", limit: "20"},
		{name: "terminator searches command name", args: []string{"--", "lookup"}, query: "lookup", limit: "20"},
		{name: "config default", args: []string{"golang"}, query: "golang", limit: "40", config: "defaults:\n  limit: 40\n"},
		{name: "limit before search term", args: []string{"--limit", "10", "golang"}, query: "golang", limit: "10"},
		{name: "equals limit overrides config", args: []string{"--limit=5", "golang"}, query: "golang", limit: "5", config: "defaults:\n  limit: 40\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			configRoot := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configRoot)
			if test.config != "" {
				configPath := filepath.Join(configRoot, internalOrg, projectName, "cli.yml")
				if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(configPath, []byte(test.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/autodiscover":
					_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v2"}}}`)
				case "/api/v2/zipcodes/search":
					if got := r.URL.Query().Get("q"); got != test.query {
						t.Errorf("search query = %q, want %q", got, test.query)
					}
					if got := r.URL.Query().Get("limit"); got != test.limit {
						t.Errorf("search limit = %q, want %q", got, test.limit)
					}
					_, _ = io.WriteString(w, `{"success":true,"data":[]}`)
				default:
					t.Errorf("unexpected request path %q", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			var stdout, stderr strings.Builder
			args := append([]string{"--server", server.URL}, test.args...)
			if err := run(args, &stdout, &stderr); err != nil {
				t.Fatalf("run() error = %v; stderr=%s", err, stderr.String())
			}
			if !strings.Contains(stdout.String(), `"success": true`) {
				t.Fatalf("search output = %q", stdout.String())
			}
		})
	}
}

func TestRunRejectsInvalidSearchLimit(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "below minimum", args: []string{"--limit", "0", "golang"}},
		{name: "above maximum", args: []string{"--limit", "251", "golang"}},
		{name: "non-search command", args: []string{"--limit", "5", "lookup", "90210"}},
		{name: "missing search term", args: []string{"--limit", "5"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var stdout, stderr strings.Builder
			err := run(test.args, &stdout, &stderr)
			want := i18n.T("en", "client.messages.invalid_search_limit", nil)
			if err == nil || err.Error() != want {
				t.Fatalf("run() error = %v, want %q", err, want)
			}
		})
	}
}

func TestConfiguredSearchLimit(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  int
		bad   bool
	}{
		{name: "missing uses default", want: 20},
		{name: "integer", value: 40, want: 40},
		{name: "numeric text", value: "25", want: 25},
		{name: "zero", value: 0, bad: true},
		{name: "over maximum", value: 251, bad: true},
		{name: "fraction", value: 2.5, bad: true},
		{name: "invalid text", value: "many", bad: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := configuredSearchLimit(test.value)
			if test.bad {
				if err == nil {
					t.Fatalf("configuredSearchLimit(%v) error = nil", test.value)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("configuredSearchLimit(%v) = %d, %v; want %d", test.value, got, err, test.want)
			}
		})
	}
}

func TestZIPCommandPathBuildsProjectRoutes(t *testing.T) {
	tests := []struct {
		args string
		want string
	}{
		{"lookup 90210", "/api/v1/zipcodes/90210"},
		{"search Beverly Hills", "/api/v1/zipcodes/search?q=Beverly+Hills"},
		{"nearby 90210 10", "/api/v1/zipcodes/nearby?radius=10&zip=90210"},
		{"city Beverly Hills", "/api/v1/zipcodes/city/Beverly%20Hills"},
		{"state ca", "/api/v1/zipcodes/state/CA"},
		{"autocomplete 902", "/api/v1/zipcodes/autocomplete?q=902"},
		{"stats", "/api/v1/zipcodes/stats"},
		{"random", "/api/v1/zipcodes/random"},
		{"dataset", "/api/v1/zipcodes.json"},
	}
	for _, test := range tests {
		t.Run(test.args, func(t *testing.T) {
			got, err := zipCommandPath(strings.Fields(test.args), "v1")
			if err != nil {
				t.Fatalf("zipCommandPath() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("zipCommandPath() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestZIPCommandPathErrorUsesRequestedLanguage(t *testing.T) {
	_, err := zipCommandPath([]string{"lookup", "abc"}, "v1", "es")
	if err == nil || err.Error() != "Uso: lookup ZIPCODE" {
		t.Fatalf("Spanish lookup usage error = %v", err)
	}
}

func TestLoadCLIConfigUsesSharedBooleanParser(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configDir := filepath.Join(configRoot, internalOrg, projectName)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "cli.yml")
	if err := os.WriteFile(path, []byte("defaults:\n  lang: it\ndebug: totally\nupdate:\n  auto: non\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if configuredClientLanguage(cfg) != "it" || !cfg.Debug || cfg.Update.Auto {
		t.Fatalf("CLI settings = lang:%q debug:%t auto:%t", configuredClientLanguage(cfg), cfg.Debug, cfg.Update.Auto)
	}
}

func TestLoadCLIConfigRemovesUnknownKeysWithBackup(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configDir := filepath.Join(configRoot, internalOrg, projectName)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "cli.yml")
	original := []byte("# client configuration\ndebug: true\nremoved_option: old-value # preserve this comment\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Debug {
		t.Fatal("known CLI setting was lost during unknown-key cleanup")
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), "removed_option") || !strings.Contains(string(cleaned), "# preserve this comment") {
		t.Fatalf("unexpected cleaned client config:\n%s", cleaned)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backup, original) {
		t.Fatal("client config backup is not a byte-for-byte copy")
	}
	info, err := os.Stat(path + ".bak")
	if err != nil {
		t.Fatalf("stat client config backup: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("client config backup mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestLoadCLIConfigDropsLegacyServerPrimaryWithoutMigration(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configDir := filepath.Join(configRoot, internalOrg, projectName)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "cli.yml")
	original := []byte("server:\n  primary: https://old.example\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.URL != "" {
		t.Fatalf("legacy server.primary was migrated to server.url: %q", cfg.Server.URL)
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), "primary:") {
		t.Fatalf("legacy server.primary remains in cleaned config:\n%s", cleaned)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backup, original) {
		t.Fatalf("legacy config backup = %q, want original %q", backup, original)
	}
}

func TestCLIConfigUsesCanonicalLogKeys(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configDir := filepath.Join(configRoot, internalOrg, projectName)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "cli.yml")
	contents := "defaults:\n  lang: fr\nlog:\n  level: debug\n  file: client.json\n  rotate: daily,10MB\n  keep: 3\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if configuredClientLanguage(cfg) != "fr" || cfg.Logging.Level != "debug" || cfg.Logging.File != "client.json" || cfg.Logging.Rotate != "daily,10MB" || cfg.Logging.Keep != "3" {
		t.Fatalf("canonical CLI config was not applied: lang=%q log=%#v", configuredClientLanguage(cfg), cfg.Logging)
	}
}

func TestInvalidCLIConfigBooleanWarningIncludesSourceLocation(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configDir := filepath.Join(configRoot, internalOrg, projectName)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "cli.yml")
	if err := os.WriteFile(path, []byte("defaults:\n  lang: en\ndebug: perhaps\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	cfg, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Debug {
		t.Fatal("invalid CLI debug boolean did not use the default")
	}
	for _, want := range []string{"cli.yml:3", "debug", "using default"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("invalid CLI boolean warning lacks %q: %s", want, output.String())
		}
	}
}

func TestRunAPISubcommandUsesConfiguredServerAndPreservesMethodBody(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v2"}}}`)
			return
		}
		if r.URL.Path != "/api/v2/server/preferences" || r.Method != http.MethodPost {
			t.Errorf("API request = %s %s", r.Method, r.URL.RequestURI())
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["theme"] != "dark" {
			t.Errorf("request payload = %#v, error = %v", payload, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"data":{"saved":true}}`)
	}))
	defer api.Close()
	var stdout, stderr strings.Builder
	if err := run([]string{"--server", api.URL, "api", "post", "/api/v2/server/preferences", `{"theme":"dark"}`}, &stdout, &stderr); err != nil {
		t.Fatalf("API request failed: %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"saved": true`) {
		t.Fatalf("API output = %q", stdout.String())
	}
}

func TestRunAPICommandRejectsAbsoluteAndInvalidRequests(t *testing.T) {
	client := &http.Client{}
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "absolute URL", method: "GET", path: "https://attacker.invalid/api/v2/server/healthz"},
		{name: "non API path", method: "GET", path: "/server/healthz"},
		{name: "dot segment", method: "GET", path: "/api/v2/../server/healthz"},
		{name: "unsupported method", method: "TRACE", path: "/api/v2/server/healthz"},
		{name: "invalid JSON", method: "POST", path: "/api/v2/server/preferences", body: "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := runAPICommand(client, "https://example.test", tc.method, tc.path, tc.body, "", io.Discard); err == nil {
				t.Fatal("expected API request validation error")
			}
		})
	}
}

func TestRunAPICommandKeepsErrorResponsesOffStdoutAndSetsExitCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"ok":false,"message":"invalid ZIP query"}`)
	}))
	defer server.Close()

	var output strings.Builder
	err := runAPICommand(server.Client(), server.URL, http.MethodGet, "/api/v1/zipcodes/search?q=bad", "", "", &output)
	if err == nil || cliExitCode(err) != 65 || !strings.Contains(err.Error(), "invalid ZIP query") {
		t.Fatalf("API error = %v, code = %d", err, cliExitCode(err))
	}
	if output.Len() != 0 {
		t.Fatalf("error response leaked to stdout: %q", output.String())
	}
}

func TestRunAPICommandLocalizesConnectionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serverURL := server.URL
	server.Close()

	err := runAPICommand(&http.Client{}, serverURL, http.MethodGet, "/api/v1/server/healthz", "", "", io.Discard, "fr")
	if err == nil || cliExitCode(err) != 69 || !strings.Contains(err.Error(), "La requête API n’a pas pu aboutir") {
		t.Fatalf("localized connection error = %v, code = %d", err, cliExitCode(err))
	}
}

func TestRunAPICommandLocalizesOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", (8<<20)+1))
	}))
	defer server.Close()

	err := runAPICommand(server.Client(), server.URL, http.MethodGet, "/api/v1/server/healthz", "", "", io.Discard, "es")
	if err == nil || !strings.Contains(err.Error(), "supera el límite de 8 MiB") {
		t.Fatalf("localized oversized response error = %v", err)
	}
}

func TestNewHTTPClientLocalizesInvalidSettings(t *testing.T) {
	tests := []struct {
		name string
		edit func(*cliConfig)
		want string
	}{
		{name: "timeout", edit: func(cfg *cliConfig) { cfg.Server.Timeout = "bad" }, want: "server.timeout doit être une durée positive"},
		{name: "retry", edit: func(cfg *cliConfig) { cfg.Server.Retry = 11 }, want: "server.retry doit être compris entre 0 et 10"},
		{name: "retry delay", edit: func(cfg *cliConfig) { cfg.Server.RetryDelay = "-1s" }, want: "server.retry_delay doit être une durée positive ou nulle"},
		{name: "cache ttl", edit: func(cfg *cliConfig) { cfg.Cache.Enabled = true; cfg.Cache.TTL = "bad" }, want: "cache.ttl doit être une durée positive"},
		{name: "cache size", edit: func(cfg *cliConfig) { cfg.Cache.Enabled = true; cfg.Cache.MaxSize = "bad" }, want: "cache.max_size doit être une taille positive"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := defaultCLIConfig()
			test.edit(cfg)
			_, _, err := newHTTPClient(cfg, "fr")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("localized validation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestNewHTTPClientCacheDirectoryFailureIsLocalized(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	cfg := defaultCLIConfig()
	cfg.Cache.Enabled = true
	_, _, err := newHTTPClient(cfg, "es")
	if err == nil {
		t.Fatal("newHTTPClient() succeeded without a cache directory")
	}
	if err.Error() != i18n.T("es", "client.messages.system_error", nil) {
		t.Fatalf("cache directory error exposed a system diagnostic: %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("cache directory error did not preserve its cause")
	}
}

func TestCLIExitCodeUsesMostSpecificWrappedCode(t *testing.T) {
	err := withCLIExitCode(69, withCLIExitCode(77, errors.New("authentication failed")))
	if got := cliExitCode(err); got != 77 {
		t.Fatalf("cliExitCode() = %d, want 77", got)
	}
	if got := cliExitCode(errors.New("general failure")); got != 1 {
		t.Fatalf("fallback cliExitCode() = %d, want 1", got)
	}
}

func TestRunValidatesAndStoresTokenOnlyInPrivateConfig(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	const token = "own_example_token"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/server/auth/check":
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Errorf("token validation Authorization header = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"kind":"owner"}}`)
		case "/api/v1/zipcodes/90210":
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Errorf("lookup Authorization header = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","latitude":34.09,"longitude":-118.41,"timezone":"America/Los_Angeles","area_codes":[]}}`)
		default:
			t.Errorf("unexpected request path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	var stdout, stderr strings.Builder
	if err := run([]string{"--server", api.URL, "--token", token, "lookup", "90210"}, &stdout, &stderr); err != nil {
		t.Fatalf("token-authenticated lookup failed: %v; stderr=%q", err, stderr.String())
	}
	cfg, path, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.Token != token {
		t.Fatalf("saved auth.token = %q, want configured token", cfg.Auth.Token)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("CLI config permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestRunRejectsArgumentsAndServerURLs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "missing zip", args: []string{"--server", "https://example.test"}},
		{name: "malformed zip", args: []string{"--server", "https://example.test", "12x45"}},
		{name: "credential URL", args: []string{"--server", "https://user" + ":pass@example.test", "90210"}},
		{name: "relative URL", args: []string{"--server", "/api", "90210"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var stdout, stderr strings.Builder
			if err := run(tc.args, &stdout, &stderr); err == nil {
				t.Fatal("run() error = nil")
			}
		})
	}
}

func TestExplicitLookupValidationErrorUsesRequestedLanguage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("unexpected request path %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
	}))
	defer server.Close()
	var stdout, stderr strings.Builder
	err := run([]string{"--lang", "es", "--server", server.URL, "lookup", "12x45"}, &stdout, &stderr)
	if err == nil || err.Error() != i18n.T("es", "client.messages.usage_lookup", nil) {
		t.Fatalf("Spanish ZIP validation error = %v", err)
	}
}

func TestCLIErrorSummaryAndHelpUseRequestedLanguage(t *testing.T) {
	var output strings.Builder
	if err := writeCLIError(&output, "es", "zipcodes-cli", withCLIExitCode(2, errors.New("falló la solicitud"))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Error: falló la solicitud") || !strings.Contains(output.String(), "Ejecuta 'zipcodes-cli --help' para ver el uso.") {
		t.Fatalf("Spanish CLI error output = %q", output.String())
	}
}

func TestWindowsHelperFailureUsesLocalizedGenericError(t *testing.T) {
	cause := errors.New("service start failed: C:\\private\\install")
	var output strings.Builder
	if err := writeWindowsHelperError(&output, "es", "zipcodes-cli", cause); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "No se pudo reiniciar el CLI actualizado") || strings.Contains(output.String(), cause.Error()) {
		t.Fatalf("Windows helper error output = %q; want localized output without system detail", output.String())
	}
}

func TestFlagParseErrorsUseRequestedLanguageWithoutGoDiagnostic(t *testing.T) {
	var stdout, stderr strings.Builder
	err := run([]string{"--lang", "es", "--removed-flag"}, &stdout, &stderr)
	if err == nil || err.Error() != "Los argumentos de la línea de comandos no son válidos." {
		t.Fatalf("Spanish flag parse error = %v", err)
	}
	if err := writeCLIError(&stderr, "es", "zipcodes-cli", err); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "Los argumentos de la línea de comandos no son válidos.") || strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Fatalf("flag parse output leaked the Go parser diagnostic: %q", stderr.String())
	}
}

func TestCLITokenErrorsUseRequestedLanguage(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "invalid API token", err: withCLIExitCode(77, errInvalidAPIToken), want: "El token de API no es válido o ha caducado."},
		{name: "empty token file", err: withCLIExitCode(66, fmt.Errorf("read token file: %w", errEmptyTokenFile)), want: "El archivo del token está vacío."},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output strings.Builder
			if err := writeCLIError(&output, "es", "zipcodes-cli", test.err); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), test.want) {
				t.Fatalf("Spanish token error output = %q; want %q", output.String(), test.want)
			}
		})
	}
}

func TestHeadlessFirstRunExplainsConfigurationPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	metadataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "public metadata is not a CLI server", http.StatusNotFound)
	}))
	defer metadataServer.Close()
	previousSite := OfficialSite
	OfficialSite = metadataServer.URL
	defer func() { OfficialSite = previousSite }()
	var stdout, stderr strings.Builder
	err := runWithDisplayEnvInput([]string{"--lang", "es"}, strings.NewReader(""), &stdout, &stderr, display.DisplayEnv{Mode: display.DisplayModeHeadless})
	if err == nil || cliExitCode(err) != 2 || !strings.Contains(err.Error(), metadataServer.URL) {
		t.Fatalf("headless first-run error = %v", err)
	}
}

func TestDomainServerURLBuildsHostsAndHonorsPort(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		port   string
		want   string
		bad    bool
	}{
		{name: "host", domain: "api.example.test", want: "https://api.example.test"},
		{name: "custom port", domain: "api.example.test", port: "8443", want: "https://api.example.test:8443"},
		{name: "port 80", domain: "api.example.test", port: "80", want: "http://api.example.test"},
		{name: "full URL ignores port", domain: "http://api.example.test/base", port: "8443", want: "http://api.example.test/base"},
		{name: "IPv6", domain: "2001:db8::1", port: "8080", want: "https://[2001:db8::1]:8080"},
		{name: "bad port", domain: "api.example.test", port: "70000", bad: true},
		{name: "path on host", domain: "api.example.test/path", bad: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := domainServerURL(test.domain, test.port)
			if test.bad {
				if err == nil {
					t.Fatalf("domainServerURL() = %q, want an error", got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("domainServerURL() = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}

func TestResolveServerAddressCandidatesSkipsIncompatibleFallback(t *testing.T) {
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"other-project","api":{"current_version":"v1"}}}`)
	}))
	defer wrong.Close()
	correct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v2"}}}`)
	}))
	defer correct.Close()
	selected, discovery, tried, err := resolveServerAddressCandidates(&http.Client{}, []serverAddressCandidate{
		{URL: wrong.URL, Source: "cli.yml server.url"},
		{URL: correct.URL, Source: "OfficialSite"},
	})
	if err != nil || selected == nil || selected.URL != correct.URL || discovery.Data.API.CurrentVersion != "v2" {
		t.Fatalf("candidate resolution = %#v, version %q, tried %#v, error %v", selected, discovery.Data.API.CurrentVersion, tried, err)
	}
	if len(tried) != 1 || tried[0] != wrong.URL {
		t.Fatalf("tried URLs = %#v, want only incompatible configured URL", tried)
	}
}

func TestResolveServerAddressCandidatesFailsExplicitSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"another-project","api":{"current_version":"v1"}}}`)
	}))
	defer server.Close()
	_, _, _, err := resolveServerAddressCandidates(&http.Client{}, []serverAddressCandidate{{
		URL: server.URL, Source: "DOMAIN", Explicit: true,
	}}, "es")
	if err == nil || err.Error() != i18n.T("es", "client.messages.server_source_failed", map[string]any{"source": "DOMAIN"}) {
		t.Fatalf("explicit incompatible server error = %v", err)
	}
}

func TestServerSetupRejectsWrongProjectBeforeSaving(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"different-project","api":{"current_version":"v1"}}}`)
	}))
	defer api.Close()
	configRoot := t.TempDir()
	configPath := filepath.Join(configRoot, "cli.yml")
	cfg := defaultCLIConfig()
	_, err := runServerSetupWizard(strings.NewReader(api.URL+"\n"), io.Discard, cfg, configPath, "es")
	if err == nil || err.Error() != i18n.T("es", "client.messages.setup_server_not_compatible", nil) {
		t.Fatalf("incompatible setup server error = %v", err)
	}
	if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incompatible server was persisted, stat error = %v", err)
	}
}

func TestRunUsesDomainCandidateWithoutPersistingIt(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("ZIPCODES_SERVER_URL", "")
	t.Setenv("ZIPCODES_TOKEN", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")
	previousSite := OfficialSite
	OfficialSite = ""
	t.Cleanup(func() { OfficialSite = previousSite })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/zipcodes/90210":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","area_codes":[]}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("DOMAIN", api.URL)
	var stdout, stderr strings.Builder
	if err := run([]string{"lookup", "90210"}, &stdout, &stderr); err != nil {
		t.Fatalf("DOMAIN server lookup failed: %v; stderr=%s", err, stderr.String())
	}
	cfg, _, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.URL != "" {
		t.Fatalf("DOMAIN candidate was persisted as server.url: %q", cfg.Server.URL)
	}
}

func TestRunUsesServerURLEnvironmentWithoutPersistingIt(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("ZIPCODES_SERVER_URL", "")
	t.Setenv("ZIPCODES_TOKEN", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")
	previousSite := OfficialSite
	OfficialSite = ""
	t.Cleanup(func() { OfficialSite = previousSite })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/zipcodes/90210":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","area_codes":[]}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("ZIPCODES_SERVER_URL", api.URL)
	var stdout, stderr strings.Builder
	if err := run([]string{"lookup", "90210"}, &stdout, &stderr); err != nil {
		t.Fatalf("server URL environment lookup failed: %v; stderr=%s", err, stderr.String())
	}
	cfg, _, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.URL != "" {
		t.Fatalf("server URL environment candidate was persisted as server.url: %q", cfg.Server.URL)
	}
}

func TestRunSavesIssuedOwnerTokenOnceAndReusesIt(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	const issued = "own_issued_once"
	var createCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/server/preferences/tokens/primary":
			if createCalls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"ok":true,"data":{"owner_token":"`+issued+`"}}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+issued {
				t.Errorf("second creation Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"created":true}}`)
		case "/api/v1/server/auth/check":
			if r.Header.Get("Authorization") != "Bearer "+issued {
				t.Errorf("saved-token validation Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"kind":"owner"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	args := []string{"--server", api.URL, "api", "post", "/api/v1/server/preferences/tokens/primary", `{}`}
	var stdout, stderr strings.Builder
	if err := run(args, &stdout, &stderr); err != nil {
		t.Fatalf("first token creation: %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), issued) || strings.Count(stderr.String(), i18n.T("en", "client.messages.owner_token_saved", map[string]any{"path": filepath.Join(configRoot, internalOrg, projectName, "cli.yml")})) != 1 {
		t.Fatalf("first creation output=%q stderr=%q", stdout.String(), stderr.String())
	}
	configPath := filepath.Join(configRoot, internalOrg, projectName, "cli.yml")
	info, err := os.Stat(configPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved CLI config info=%v error=%v", info, err)
	}
	cfg, _, err := loadConfig()
	if err != nil || cfg.Auth.Token != issued {
		t.Fatalf("saved owner token=%q error=%v", cfg.Auth.Token, err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run(args, &stdout, &stderr); err != nil {
		t.Fatalf("second token creation: %v; stderr=%s", err, stderr.String())
	}
	if createCalls.Load() != 2 || strings.Contains(stderr.String(), i18n.T("en", "client.messages.owner_token_saved", map[string]any{"path": configPath})) {
		t.Fatalf("second creation calls=%d stderr=%q", createCalls.Load(), stderr.String())
	}
}

func TestRunDoesNotSaveOwnerTokenWhenTOKENEnvironmentIsUsed(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("ZIPCODES_TOKEN", "")
	const supplied = "own_supplied_environment"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/server/auth/check":
			if r.Header.Get("Authorization") != "Bearer "+supplied {
				t.Errorf("token validation Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"kind":"owner"}}`)
		case "/api/v1/server/preferences/tokens/primary":
			if r.Header.Get("Authorization") != "Bearer "+supplied {
				t.Errorf("API Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"owner_token":"own_new_token"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("DOMAIN", "")
	t.Setenv("ZIPCODES_SERVER_URL", "")
	t.Setenv("TOKEN", supplied)
	var stdout, stderr strings.Builder
	args := []string{"--server", api.URL, "api", "post", "/api/v1/server/preferences/tokens/primary", `{}`}
	if err := run(args, &stdout, &stderr); err != nil {
		t.Fatalf("API request with TOKEN failed: %v; stderr=%s", err, stderr.String())
	}
	cfg, _, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.Token != "" || strings.Contains(stderr.String(), "Saved your owner token") {
		t.Fatalf("environment token run saved an owner token: auth.token=%q stderr=%q", cfg.Auth.Token, stderr.String())
	}
}

func TestRunHandlesServerErrorsAndInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want string
	}{
		{name: "API error", code: http.StatusNotFound, body: `{"error":{"message":"ZIP code not found"}}`, want: "ZIP code not found"},
		{name: "unsuccessful envelope", code: http.StatusOK, body: `{"ok":false}`, want: "unsuccessful"},
		{name: "invalid JSON", code: http.StatusOK, body: `{`, want: "server response could not be decoded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/autodiscover" {
					_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
					return
				}
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			var stdout, stderr strings.Builder
			err := run([]string{"--server", server.URL, "lookup", "90210"}, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLookupDecodeErrorUsesRequestedLanguage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{`)
	}))
	defer server.Close()
	_, err := lookupZipWithToken(server.Client(), server.URL, "v1", "90210", "", "es")
	if err == nil || !strings.Contains(err.Error(), "No se pudo decodificar la respuesta del servidor.") {
		t.Fatalf("Spanish response decoding error = %v", err)
	}
}

func TestRunHelpAndVersion(t *testing.T) {
	var stdout, stderr strings.Builder
	if err := run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatalf("help error = %v", err)
	}
	if !strings.Contains(stdout.String(), "Search ZIP codes, look up an exact code") || !strings.Contains(stdout.String(), "-limit value") || !strings.Contains(stdout.String(), "screen readers: use CLI commands below") || stderr.Len() != 0 {
		t.Errorf("help stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
	stdout.Reset()
	if err := run([]string{"--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("version error = %v", err)
	}
	if !strings.Contains(stdout.String(), "devel") {
		t.Errorf("version = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Built:") || !strings.Contains(stdout.String(), "OS/Arch:") {
		t.Errorf("version labels missing: %q", stdout.String())
	}
	stdout.Reset()
	if err := run([]string{"--lang", "es", "--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("localized version error = %v", err)
	}
	if !strings.Contains(stdout.String(), "Compilado:") || !strings.Contains(stdout.String(), "Sistema/arquitectura:") {
		t.Errorf("Spanish version = %q", stdout.String())
	}
	stdout.Reset()
	if err := run([]string{"-v"}, &stdout, &stderr); err != nil {
		t.Fatalf("short version error = %v", err)
	}
	if !strings.Contains(stdout.String(), "devel") {
		t.Errorf("short version = %q", stdout.String())
	}
}

func TestRunVersionUnavailableBuildDateUsesSelectedLanguage(t *testing.T) {
	previousBuildEpoch, previousBuildDate := BuildEpoch, BuildDate
	BuildEpoch, BuildDate = "0", "N/A"
	t.Cleanup(func() { BuildEpoch, BuildDate = previousBuildEpoch, previousBuildDate })

	var stdout, stderr strings.Builder
	if err := run([]string{"--lang", "es", "--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("version error = %v", err)
	}
	if !strings.Contains(stdout.String(), "Compilado: No disponible") || strings.Contains(stdout.String(), "Compilado: N/A") {
		t.Fatalf("unavailable build date was not localized: %q", stdout.String())
	}
}

func TestBuildDateUsesEpochAsUTCWholeSeconds(t *testing.T) {
	previousBuildEpoch := BuildEpoch
	BuildEpoch = "1765112713"
	t.Cleanup(func() { BuildEpoch = previousBuildEpoch })
	if got, want := buildDate(), "2025-12-07T13:05:13Z"; got != want {
		t.Fatalf("buildDate() = %q, want %q", got, want)
	}
}

func TestRunVersionOutputFailureIsLocalized(t *testing.T) {
	err := run([]string{"--lang", "es", "--version"}, clientOutputFailure{}, io.Discard)
	if err == nil || err.Error() != i18n.T("es", "client.messages.system_error", nil) {
		t.Fatalf("Spanish version output failure = %v", err)
	}
	if !errors.Is(err, errors.Unwrap(err)) || errors.Unwrap(err) == nil || strings.Contains(err.Error(), "private output device detail") {
		t.Fatalf("version output failure did not retain a hidden cause: %v", err)
	}
}

func TestVerboseRequestDetailsUseSelectedLanguage(t *testing.T) {
	trace := &requestTrace{
		started:   time.Now().Add(-time.Second),
		server:    "https://example.test",
		requestID: "request-123",
	}
	var output strings.Builder
	if err := writeVerboseDetails(&output, trace, "es"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Servidor:", "ID de solicitud:", "Tiempo transcurrido:", "https://example.test", "request-123"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("Spanish verbose details missing %q: %q", want, output.String())
		}
	}
}

func TestClientDebugStatusUsesSelectedLanguage(t *testing.T) {
	got := formatClientDebugStatus("es", "zipcodes-cli", "CLI", "example.test", "v1")
	if got != "DEBUG cliente=zipcodes-cli modo=CLI servidor=example.test API=v1" {
		t.Fatalf("Spanish debug status = %q", got)
	}
}

func TestRunTUIRepeatsLookupsAndQuits(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var lookups atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
			return
		}
		lookups.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","area_codes":["310"]}}`)
	}))
	defer api.Close()

	var tuiOutput strings.Builder
	if err := runTUI(api.Client(), api.URL, "v1", strings.NewReader("90210\nq\n"), &tuiOutput, "dark"); err != nil {
		t.Fatalf("runTUI() error = %v", err)
	}
	if lookups.Load() != 1 || !strings.Contains(tuiOutput.String(), "City: Beverly Hills") || !strings.Contains(tuiOutput.String(), "State: CA") || !strings.Contains(tuiOutput.String(), "q to quit") {
		t.Fatalf("TUI output or lookup count invalid: count=%d output=%q", lookups.Load(), tuiOutput.String())
	}
}

func TestLineTUIQuitPromptUsesSelectedLanguage(t *testing.T) {
	var output strings.Builder
	preferences := clientPreferences{language: "es", colorMode: "no", mouse: false, unicode: true}
	if err := runLineTUIWithToken(nil, "", "", strings.NewReader("q\n"), &output, "dark", "", preferences); err != nil {
		t.Fatalf("runLineTUIWithToken() error = %v", err)
	}
	if got := output.String(); !strings.Contains(got, "Código postal (escribe q para salir): ") || strings.Contains(got, "q to quit") {
		t.Fatalf("Spanish line-TUI prompt = %q", got)
	}
}

func TestLineTUIWritesLookupErrorsToStderr(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer api.Close()

	var output, errorOutput strings.Builder
	preferences := clientPreferences{language: "es", colorMode: "off", mouse: false, unicode: true}
	if err := runLineTUIWithWriters(api.Client(), api.URL, "v1", strings.NewReader("90210\nq\n"), &output, &errorOutput, "dark", "", preferences); err != nil {
		t.Fatalf("runLineTUIWithWriters() error = %v", err)
	}
	wantError := i18n.T("es", "client.messages.server_http_status", map[string]any{"status": http.StatusNotFound})
	if strings.Contains(output.String(), wantError) {
		t.Fatalf("lookup error was written to result output: %q", output.String())
	}
	if !strings.Contains(errorOutput.String(), wantError) {
		t.Fatalf("lookup error output = %q, want stderr to contain %q", errorOutput.String(), wantError)
	}
}

func TestRunAutomaticallySelectsTUIAndRunsSetup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var discoveryRequests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("unexpected request path during setup: %s", r.URL.Path)
			return
		}
		discoveryRequests.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
	}))
	defer api.Close()

	var output, stderr strings.Builder
	environment := display.DisplayEnv{Mode: display.DisplayModeTUI, IsTerminal: true}
	err := runWithDisplayEnvInput(nil, strings.NewReader(api.URL+"\n\n\n\nq\n"), &output, &stderr, environment)
	if err != nil {
		t.Fatalf("auto-selected TUI run failed: %v; stderr=%q", err, stderr.String())
	}
	if discoveryRequests.Load() != 2 || !strings.Contains(output.String(), "Server URL:") || !strings.Contains(output.String(), "ZIP code") {
		t.Fatalf("setup/TUI flow = requests:%d output:%q", discoveryRequests.Load(), output.String())
	}
	cfg, _, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.URL != api.URL {
		t.Fatalf("setup server was not saved: %q", cfg.Server.URL)
	}
}

func TestRunRejectsRemovedUIModeFlag(t *testing.T) {
	var stdout, stderr strings.Builder
	err := run([]string{"--lang", "es", "--tui"}, &stdout, &stderr)
	if err == nil || err.Error() != "Los argumentos de la línea de comandos no son válidos." || strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Fatalf("removed --tui flag error = %v", err)
	}
}

func TestGUISessionProjectCommandUsesCurrentAPIVersion(t *testing.T) {
	session := &guiSession{server: "https://first.example", apiVersion: "v1"}
	path, err := session.projectCommandPath("lookup", "90210")
	if err != nil || path != "/api/v1/zipcodes/90210" {
		t.Fatalf("initial GUI command path = %q, %v", path, err)
	}
	session.mu.Lock()
	session.server = "https://second.example"
	session.apiVersion = "v2"
	session.mu.Unlock()
	path, err = session.projectCommandPath("lookup", "90210")
	if err != nil || path != "/api/v2/zipcodes/90210" {
		t.Fatalf("reconnected GUI command path = %q, %v", path, err)
	}
}

func TestCLIHelpUsesRequestedLanguage(t *testing.T) {
	var stdout, stderr strings.Builder
	if err := runWithDisplayEnvInput([]string{"--lang", "fr", "--help"}, strings.NewReader(""), &stdout, &stderr, display.DisplayEnv{}); err != nil {
		t.Fatalf("show French CLI help: %v", err)
	}
	if !strings.Contains(stdout.String(), "Utilisation :") || !strings.Contains(stdout.String(), "URL de base du serveur") || !strings.Contains(stdout.String(), "Rechercher un code ZIP") || !strings.Contains(stdout.String(), "lecteurs d’écran") {
		t.Fatalf("French CLI help is missing translated text: %s", stdout.String())
	}
}

func TestBootstrapHelpLanguageDoesNotLoadConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "cli.yml")
	if err := os.WriteFile(configPath, []byte("defaults:\n  lang: es\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANG", "de_DE.UTF-8")

	if got := resolveCLIHelpLanguage([]string{"--config", configPath, "lookup", "--help"}); got != "fr" {
		t.Fatalf("bootstrap help language with config = %q, want French from LC_ALL", got)
	}
	if got := resolveCLIHelpLanguage([]string{"--config", configPath, "--lang", "it", "--help"}); got != "it" {
		t.Fatalf("bootstrap help language with explicit flag = %q, want Italian", got)
	}
}

func TestSelectClientDisplayMode(t *testing.T) {
	for _, test := range []struct {
		name         string
		configured   string
		environment  display.DisplayEnv
		command      bool
		guiAvailable bool
		want         display.DisplayMode
		wantError    string
	}{
		{name: "command beats forced TUI", configured: "tui", environment: display.DisplayEnv{Mode: display.DisplayModeHeadless}, command: true, want: display.DisplayModeCLI},
		{name: "auto terminal", configured: "auto", environment: display.DisplayEnv{Mode: display.DisplayModeTUI, IsTerminal: true}, want: display.DisplayModeTUI},
		{name: "GUI build prefers native GUI", configured: "auto", environment: display.DisplayEnv{Mode: display.DisplayModeGUI, IsTerminal: true, HasDisplay: true}, guiAvailable: true, want: display.DisplayModeGUI},
		{name: "static build falls back to TUI in auto mode", configured: "auto", environment: display.DisplayEnv{Mode: display.DisplayModeGUI, IsTerminal: true, HasDisplay: true}, want: display.DisplayModeTUI},
		{name: "forced GUI does not fall back to TUI", configured: "gui", environment: display.DisplayEnv{Mode: display.DisplayModeGUI, IsTerminal: true, HasDisplay: true}, wantError: "native GUI is unavailable"},
		{name: "forced GUI works with display and GUI build", configured: "gui", environment: display.DisplayEnv{Mode: display.DisplayModeGUI, IsTerminal: true, HasDisplay: true}, guiAvailable: true, want: display.DisplayModeGUI},
		{name: "headless rejected", configured: "auto", environment: display.DisplayEnv{Mode: display.DisplayModeHeadless}, wantError: "interactive terminal"},
		{name: "forced TUI needs terminal", configured: "tui", environment: display.DisplayEnv{Mode: display.DisplayModeCLI}, wantError: "requires an interactive terminal"},
		{name: "dumb terminal cannot force TUI", configured: "tui", environment: display.DisplayEnv{IsTerminal: true, TerminalType: "dumb"}, wantError: "requires an interactive terminal"},
		{name: "unknown config rejected", configured: "graphical", environment: display.DisplayEnv{}, wantError: "display.mode must be"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := selectClientDisplayMode(test.configured, test.environment, test.command, test.guiAvailable)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("selectClientDisplayMode() error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("selectClientDisplayMode() = %d, %v; want %d", got, err, test.want)
			}
		})
	}
}

func TestSelectClientDisplayModeErrorUsesRequestedLanguage(t *testing.T) {
	_, err := selectClientDisplayMode("graphical", display.DisplayEnv{}, false, false, "es")
	if err == nil || !strings.Contains(err.Error(), "display.mode debe ser auto, gui o tui") {
		t.Fatalf("Spanish display mode error = %v", err)
	}
}

func TestRunAPIUIRequestUsesServerMessageForErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"ok":false,"error":"FORBIDDEN","message":"owner token required","details":{}}`)
	}))
	defer server.Close()

	response, err := runAPIUIRequest(server.Client(), server.URL, http.MethodGet, "/api/v1/server/private", "", "")
	if err == nil || err.Error() != "owner token required" {
		t.Fatalf("runAPIUIRequest() error = %v, want API message", err)
	}
	if response != "" {
		t.Fatalf("runAPIUIRequest() response = %q, want empty error response", response)
	}
}

func TestClientRequestsSendAcceptLanguage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Language"); got != "fr" {
			t.Errorf("Accept-Language = %q, want fr on %s", got, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"}}}`)
		case "/api/v1/server/auth/check", "/api/v1/test":
			_, _ = io.WriteString(w, `{"ok":true,"data":{}}`)
		case "/api/v1/zipcodes/90210":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"zip":"90210","city":"Beverly Hills","state":"CA","county":"Los Angeles","latitude":34.09,"longitude":-118.41,"timezone":"America/Los_Angeles","area_codes":["310"]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := server.Client()
	discovery, err := discoverAPIVersion(client, server.URL, "fr")
	if err != nil {
		t.Fatalf("discover API version: %v", err)
	}
	if err := validateAPIToken(client, server.URL, discovery.Data.API.CurrentVersion, "token", "fr"); err != nil {
		t.Fatalf("validate token: %v", err)
	}
	if _, err := lookupZipWithToken(client, server.URL, discovery.Data.API.CurrentVersion, "90210", "", "fr"); err != nil {
		t.Fatalf("lookup ZIP: %v", err)
	}
	if err := runAPICommand(client, server.URL, http.MethodGet, "/api/v1/test", "", "", io.Discard, "fr"); err != nil {
		t.Fatalf("run generic API request: %v", err)
	}
}

func TestClientRequestConstructionAndTransportFailuresUseSelectedLanguage(t *testing.T) {
	for _, test := range []struct {
		name string
		call func() error
		want string
	}{
		{
			name: "lookup request construction",
			call: func() error {
				_, err := lookupZipWithToken(http.DefaultClient, "http://%zz", "v1", "90210", "", "es")
				return err
			},
			want: "No se pudo crear la solicitud de API:",
		},
		{
			name: "discovery request construction",
			call: func() error {
				_, err := discoverAPIVersionWithToken(http.DefaultClient, "http://%zz", "", "es")
				return err
			},
			want: "No se pudo crear la solicitud de API:",
		},
		{
			name: "token validation request construction",
			call: func() error {
				return validateAPIToken(http.DefaultClient, "http://%zz", "v1", "token", "es")
			},
			want: "No se pudo crear la solicitud de API:",
		},
		{
			name: "token validation transport failure",
			call: func() error {
				cause := errors.New("private transport diagnostic")
				client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, cause
				})}
				err := validateAPIToken(client, "https://example.test", "v1", "token", "es")
				if !errors.Is(err, cause) {
					t.Fatalf("transport cause not retained: %v", err)
				}
				return err
			},
			want: "No se pudo completar la solicitud API.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.call()
			if err == nil || !strings.HasPrefix(err.Error(), test.want) {
				t.Fatalf("error = %v, want prefix %q", err, test.want)
			}
			if strings.Contains(err.Error(), "private transport diagnostic") {
				t.Fatalf("localized error exposed transport details: %v", err)
			}
		})
	}
}

func TestCLIHTTPFallbackUsesSelectedLanguage(t *testing.T) {
	err := cliHTTPError(http.StatusServiceUnavailable, "", "es")
	if err == nil || err.Error() != "El servidor respondió con HTTP 503." || cliExitCode(err) != 69 {
		t.Fatalf("Spanish HTTP fallback = %v (exit %d)", err, cliExitCode(err))
	}
}

func TestCompareVersions(t *testing.T) {
	for _, test := range []struct {
		left, right string
		want        int
	}{
		{"1.2.3", "1.2.4", -1},
		{"v1.2.3", "1.2.3", 0},
		{"1.2.3", "1.2.3-beta", 0},
		{"1.2.3-beta", "1.2.4-beta", -1},
		{"20261226120000-beta", "20261227120000-beta", -1},
		{"a1b2c3d", "a1b2c3d", 0},
		{"a1b2c3d", "d4e5f6a", -1},
		{"1.2.3-rc.1", "1.2.3", -1},
	} {
		if got := compareVersions(test.left, test.right); got != test.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", test.left, test.right, got, test.want)
		}
	}
}

func TestCLIVersionFormatsAndUpdatePolicy(t *testing.T) {
	for _, test := range []struct {
		version string
		valid   bool
	}{
		{"1.2.3", true},
		{"v1.2.3", true},
		{"V1.2.3", true},
		{"1.2.3-beta", true},
		{"v1.2.3-beta", true},
		{"20261227120000-beta", true},
		{"20260230120000-beta", false},
		{"a1b2c3d", true},
		{"a1b2c3d4", false},
		{"1.2.3-rc.1", false},
		{"1.02.3", false},
	} {
		if got := validCLIVersion(test.version); got != test.valid {
			t.Errorf("validCLIVersion(%q) = %v, want %v", test.version, got, test.valid)
		}
	}

	for _, test := range []struct {
		current, published string
		want               bool
	}{
		{"1.2.3", "1.2.4", true},
		{"1.2.3", "1.2.3", false},
		{"1.2.3", "20261227120000-beta", true},
		{"20261226120000-beta", "20261227120000-beta", true},
		{"20261227120000-beta", "1.2.3-beta", true},
		{"a1b2c3d", "a1b2c3d", false},
		{"a1b2c3d", "d4e5f6a", true},
		{"devel", "1.2.3", true},
	} {
		if got := cliVersionNeedsUpdate(test.current, test.published); got != test.want {
			t.Errorf("cliVersionNeedsUpdate(%q, %q) = %v, want %v", test.current, test.published, got, test.want)
		}
	}

	for _, test := range []struct {
		current, minimum string
		want             bool
	}{
		{"1.2.3", "1.2.4", true},
		{"1.2.4", "1.2.4", false},
		{"20261226120000-beta", "20261227120000-beta", true},
		{"20261227120000-beta", "1.2.3-beta", true},
		{"a1b2c3d", "d4e5f6a", true},
		{"devel", "a1b2c3d", true},
		{"1.2.3", "invalid", false},
	} {
		if got := cliVersionBelowMinimum(test.current, test.minimum); got != test.want {
			t.Errorf("cliVersionBelowMinimum(%q, %q) = %v, want %v", test.current, test.minimum, got, test.want)
		}
	}
}

func TestDisplayVersionUsesDevelForUnidentifiedBuild(t *testing.T) {
	for _, test := range []struct {
		version, commit, want string
	}{
		{"1.2.3", "a1b2c3d", "1.2.3"},
		{"devel", "a1b2c3d4e5f6", "a1b2c3d"},
		{"devel", "", "devel"},
	} {
		if got := displayVersion(test.version, test.commit); got != test.want {
			t.Errorf("displayVersion(%q, %q) = %q, want %q", test.version, test.commit, got, test.want)
		}
	}
}

func TestRunRefusesCLIBelowServerMinimum(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("lookup should not run for an unsupported CLI version: %s", r.URL.Path)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"data":{"name":"zipcodes","api":{"current_version":"v1"},"cli_min_version":"999.0.0"}}`)
	}))
	defer api.Close()
	var stdout, stderr strings.Builder
	err := run([]string{"--lang", "es", "--server", api.URL, "lookup", "90210"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "el servidor requiere 999.0.0") || !strings.Contains(err.Error(), "--update yes") {
		t.Fatalf("run() error = %v", err)
	}
}

func TestWriteLookupFormats(t *testing.T) {
	body := lookupResponse{}
	body.Data.Zip = "90210"
	body.Data.City = "Beverly Hills"
	body.Data.State = "CA"
	body.Data.StateFull = "California"
	body.Data.County = "Los Angeles"
	body.Data.Latitude = 34.0901
	body.Data.Longitude = -118.4065
	body.Data.AreaCodes = []string{"310", "424"}

	var jsonOutput strings.Builder
	if err := writeLookupFormat(&jsonOutput, body, "json"); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(jsonOutput.String()), &decoded); err != nil {
		t.Fatalf("JSON output is invalid: %v", err)
	}
	if decoded["zip"] != "90210" || decoded["city"] != "Beverly Hills" {
		t.Fatalf("JSON output = %v", decoded)
	}

	var plainOutput strings.Builder
	if err := writeLookupFormat(&plainOutput, body, "plain"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainOutput.String(), "Beverly Hills, CA (California) (90210)") {
		t.Fatalf("plain output = %q", plainOutput.String())
	}

	var tableOutput strings.Builder
	if err := writeLookupFormat(&tableOutput, body, "table"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tableOutput.String(), "State: CA (California)") {
		t.Fatalf("table output = %q", tableOutput.String())
	}
	if err := writeLookupFormat(io.Discard, body, "xml"); err == nil {
		t.Fatal("unsupported output format was accepted")
	}
}

func TestResolveConfigPath(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "dev.yaml"), []byte("server:\n  url: https://example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "default", want: filepath.Join(configDir, "cli.yml")},
		{name: "profile auto detects yaml", input: "dev", want: filepath.Join(configDir, "dev.yaml")},
		{name: "explicit extension", input: "dev.yaml", want: filepath.Join(configDir, "dev.yaml")},
	} {
		got, err := resolveConfigPath(test.input, configDir)
		if err != nil || got != test.want {
			t.Fatalf("resolveConfigPath(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
}

func TestReadTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readTokenFile(path)
	if err != nil || got != "secret-token" {
		t.Fatalf("readTokenFile() = %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokenFile(path); err == nil {
		t.Fatal("empty token file was accepted")
	}
}

func TestParseTruthyFlagAndSpaceSyntax(t *testing.T) {
	for _, value := range []string{"true", "yes", "on", "1", "enable", "enabled", "yep", "yup", "yeah", "affirmative", "aye", "si", "oui", "da", "hai", "totally", "sure", "ok", "accept", "allow", "grant", "y", "t"} {
		if got, ok := parseTruthy(value); !ok || !got {
			t.Errorf("parseTruthy(%q) = %v, %v; want true, true", value, got, ok)
		}
	}
	for _, value := range []string{"false", "no", "off", "0", "disable", "disabled", "nope", "nah", "nay", "negative", "nein", "non", "niet", "iie", "lie", "never", "noway", "deny", "reject", "block", "revoke", "n", "f"} {
		if got, ok := parseTruthy(value); !ok || got {
			t.Errorf("parseTruthy(%q) = %v, %v; want false, true", value, got, ok)
		}
	}
	if _, ok := parseTruthy("sometimes"); ok {
		t.Error("unknown boolean value was accepted")
	}
	got := normalizeBooleanFlagArgs([]string{"--debug", "no", "90210"}, "--debug")
	if strings.Join(got, " ") != "--debug=no 90210" {
		t.Fatalf("normalized boolean args = %v", got)
	}
}

func TestClientLanguageAndColorResolution(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANG", "fr_FR.UTF-8")
	if got := resolveClientLanguage("", "ar"); got != "ar" {
		t.Fatalf("config language = %q, want ar", got)
	}
	if got := resolveClientLanguage("it", "ar"); got != "it" {
		t.Fatalf("flag language = %q, want it", got)
	}
	if got := resolveClientLanguage("unsupported", "ar"); got != "en" {
		t.Fatalf("invalid explicit language = %q, want en", got)
	}
	if got := resolveClientLanguage("", ""); got != "de" {
		t.Fatalf("LC_ALL language = %q, want de", got)
	}
	t.Setenv("LC_ALL", "")
	if got := resolveClientLanguage("", ""); got != "fr" {
		t.Fatalf("LANG language = %q, want fr", got)
	}
	if got := resolveColorMode("", "no", "yes"); got != "no" {
		t.Fatalf("environment color mode = %q, want first output env value no", got)
	}
	if got := resolveColorMode("auto", "no", "yes"); got != "no" {
		t.Fatalf("auto color mode did not defer to environment = %q, want no", got)
	}
	if got := resolveColorMode("auto", "auto", "yes"); got != "yes" {
		t.Fatalf("auto color modes did not defer to config = %q, want yes", got)
	}
	if got := resolveColorMode("yes", "no", "no"); got != "yes" {
		t.Fatalf("flag color mode = %q, want yes", got)
	}
	for _, value := range []string{"on", "off", "enabled", "disabled", "1", "0"} {
		if !validColorMode(value) {
			t.Errorf("validColorMode(%q) = false, want true", value)
		}
	}
	t.Setenv("NO_COLOR", "1")
	if enabled, err := resolveColorEnabled("auto", io.Discard, "en"); err != nil || enabled {
		t.Fatalf("NO_COLOR auto behavior = %v, %v; want disabled", enabled, err)
	}
}

func TestInvalidColorModeUsesSelectedLanguage(t *testing.T) {
	if _, err := resolveColorEnabled("invalid", io.Discard, "es"); err == nil || err.Error() != "Modo de color no válido invalid; elija auto, on, off o un valor booleano reconocido." {
		t.Fatalf("Spanish invalid color mode error = %v", err)
	}
}

func TestSaveSetupConnectionCanSetNamedProfileAsDefault(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	defaultConfig, defaultPath, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	defaultConfig.Server.URL = "https://old.example"
	defaultConfig.Auth.Token = "old-token"
	if err := saveConfig(defaultConfig, defaultPath); err != nil {
		t.Fatal(err)
	}
	profileConfig, profilePath, err := loadConfigFor("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSetupConnection(profileConfig, profilePath, "https://new.example", "new-token", true); err != nil {
		t.Fatal(err)
	}
	defaultConfig, _, err = loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	profileConfig, _, err = loadConfigFor("work")
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]*cliConfig{"default": defaultConfig, "profile": profileConfig} {
		if cfg.Server.URL != "https://new.example" || cfg.Auth.Token != "new-token" {
			t.Errorf("%s connection = %q/%q", name, cfg.Server.URL, cfg.Auth.Token)
		}
	}
}

func TestPromptSetupChoiceUsesDefaultAndRejectsUnknownAnswer(t *testing.T) {
	for _, test := range []struct {
		input        string
		defaultValue bool
		want         bool
		wantErr      bool
	}{
		{input: "\n", defaultValue: true, want: true},
		{input: "no\n", defaultValue: true, want: false},
		{input: "yes\n", want: true},
		{input: "maybe\n", wantErr: true},
	} {
		got, err := promptSetupChoice(bufio.NewReader(strings.NewReader(test.input)), io.Discard, "Save", test.defaultValue)
		if (err != nil) != test.wantErr || got != test.want {
			t.Errorf("promptSetupChoice(%q, %t) = %t, %v", test.input, test.defaultValue, got, err)
		}
	}
}

func TestCLIUpdatePromptAndConsentRules(t *testing.T) {
	tests := []struct {
		name       string
		env        display.DisplayEnv
		mode       display.DisplayMode
		action     string
		auto       bool
		wantPrompt bool
		wantAuto   bool
	}{
		{name: "interactive terminal prompts", env: display.DisplayEnv{IsTerminal: true}, mode: display.DisplayModeCLI, wantPrompt: true},
		{name: "dumb terminal honors automatic consent", env: display.DisplayEnv{IsTerminal: true, TerminalType: "dumb"}, mode: display.DisplayModeCLI, auto: true, wantAuto: true},
		{name: "GUI prompts", mode: display.DisplayModeGUI, wantPrompt: true},
		{name: "non-interactive auto-update requires consent", mode: display.DisplayModeHeadless, auto: true, wantAuto: true},
		{name: "non-interactive update remains disabled by default", mode: display.DisplayModeHeadless},
		{name: "explicit update bypasses prompt and auto", env: display.DisplayEnv{IsTerminal: true}, mode: display.DisplayModeCLI, action: "yes", auto: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldPromptForCLIUpdate(test.env, test.action, test.mode); got != test.wantPrompt {
				t.Errorf("shouldPromptForCLIUpdate() = %t, want %t", got, test.wantPrompt)
			}
			if got := shouldAutoUpdateCLI(test.auto, test.env, test.action, test.mode); got != test.wantAuto {
				t.Errorf("shouldAutoUpdateCLI() = %t, want %t", got, test.wantAuto)
			}
		})
	}
}

func TestCLIUpdateMessagesUseResolvedLanguage(t *testing.T) {
	var prompt strings.Builder
	if _, err := promptForCLIUpdate(strings.NewReader("\n"), &prompt, "1.2.3", "fr"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt.String(), "La mise à jour CLI 1.2.3 est disponible") {
		t.Fatalf("French update prompt = %q", prompt.String())
	}
	var discovery discoveryResponse
	discovery.Data.CLIVersions = map[string]cliVersionInfo{
		"linux-amd64": {Version: "1.2.3", SHA256: strings.Repeat("a", 64)},
	}
	var output strings.Builder
	if err := reportCLIUpdate(&output, "1.0.0", discovery, "linux", "amd64", "es"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Actualización de CLI disponible: 1.2.3") || !strings.Contains(output.String(), "--update yes") {
		t.Fatalf("Spanish update output = %q", output.String())
	}
	output.Reset()
	if err := reportCLIUpdate(&output, "1.0.0", discoveryResponse{}, "linux", "amd64", "es"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "No hay ninguna actualización de CLI disponible") {
		t.Fatalf("Spanish no-update output = %q", output.String())
	}
}
