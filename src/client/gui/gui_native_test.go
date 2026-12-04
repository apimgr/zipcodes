//go:build gui && (linux || darwin || windows)

package gui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/state"
)

func TestValidateAPIRequestUsesSelectedLanguage(t *testing.T) {
	err := validateAPIRequest("TRACE", "/api/v1/zipcodes/90210", "", "fr")
	if err == nil || !strings.Contains(err.Error(), "La méthode") {
		t.Fatalf("French API validation error = %v", err)
	}
}

func TestRunMissingLookupUsesSelectedLanguage(t *testing.T) {
	err := Run(Options{Language: "es"})
	if err == nil || err.Error() != "El controlador de búsqueda de códigos ZIP del cliente no está disponible." {
		t.Fatalf("Spanish missing lookup error = %v", err)
	}
}

func TestValidateServerURLUsesSelectedLanguage(t *testing.T) {
	err := validateServerURL("file:///etc/passwd", "fr")
	if err == nil || !strings.Contains(err.Error(), i18n.T("fr", "client.setup.invalid_server", nil)) {
		t.Fatalf("French server URL validation error = %v", err)
	}
}

func TestCalculateGUILayoutAdaptsToDisplaySizeAndScale(t *testing.T) {
	tests := []struct {
		name      string
		width     int
		height    int
		dpi       float64
		mode      string
		columns   int
		sidebar   bool
		minWidth  int
		minHeight int
	}{
		{name: "mobile", width: 1024, height: 768, dpi: 1, mode: "mobile", columns: 1, minWidth: 800, minHeight: 600},
		{name: "compact", width: 1280, height: 720, dpi: 1, mode: "compact", columns: 1, sidebar: true, minWidth: 800, minHeight: 600},
		{name: "standard", width: 1920, height: 1080, dpi: 1, mode: "standard", columns: 2, sidebar: true, minWidth: 800, minHeight: 600},
		{name: "wide", width: 2560, height: 1440, dpi: 1, mode: "wide", columns: 3, sidebar: true, minWidth: 800, minHeight: 600},
		{name: "dashboard", width: 3840, height: 2160, dpi: 2, mode: "dashboard", columns: 4, sidebar: true, minWidth: 1600, minHeight: 1200},
		{name: "short viewport", width: 3840, height: 500, dpi: 1, mode: "mobile", columns: 1, minWidth: 800, minHeight: 600},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			layout := calculateGUILayout(test.width, test.height, test.dpi)
			if layout.Mode != test.mode || layout.Columns != test.columns || layout.Sidebar != test.sidebar {
				t.Fatalf("layout = %#v, want mode=%q columns=%d sidebar=%t", layout, test.mode, test.columns, test.sidebar)
			}
			if layout.MinWidth != test.minWidth || layout.MinHeight != test.minHeight {
				t.Fatalf("minimum size = %dx%d, want %dx%d", layout.MinWidth, layout.MinHeight, test.minWidth, test.minHeight)
			}
		})
	}
}

func TestShowErrorOpensModal(t *testing.T) {
	model := &guiState{
		options: Options{Language: "fr"},
		ui:      app.New(),
		status:  state.NewSignal(""),
	}
	model.showError("Le serveur a refusé la demande.")
	if model.status.Get() != "Le serveur a refusé la demande." {
		t.Fatalf("status = %q", model.status.Get())
	}
	if model.errorDialog == nil || !model.errorDialog.IsOpen() {
		t.Fatal("showError did not open a modal dialog")
	}
}

func TestZIPCommandScreensAreReachableFromGUIHome(t *testing.T) {
	model := &guiState{
		options: Options{Language: "en", CommandRequest: func(command, input string) (string, error) {
			return command + ":" + input, nil
		}},
		ui:            app.New(),
		status:        state.NewSignal(""),
		command:       state.NewSignal(""),
		commandArg:    state.NewSignal("90210"),
		commandResult: state.NewSignal(""),
	}
	if model.homeScreen() == nil {
		t.Fatal("GUI home screen was unavailable")
	}
	for _, command := range zipCommands {
		model.command.Set(command)
		if model.projectCommandScreen() == nil {
			t.Errorf("GUI screen for %q was unavailable", command)
		}
		model.runProjectCommand()
		if model.commandResult.Get() != command+":90210" {
			t.Errorf("GUI command %q produced %q", command, model.commandResult.Get())
		}
	}
}

func TestGenericAPICommandHasReachableGUIRequestScreen(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	model := &guiState{
		options: Options{Language: "en", APIRequest: func(method, path, body string) (string, error) {
			gotMethod, gotPath, gotBody = method, path, body
			return `{"ok":true}`, nil
		}},
		ui:          app.New(),
		status:      state.NewSignal(""),
		apiMethod:   state.NewSignal("POST"),
		apiPath:     state.NewSignal("/api/v1/server/preferences"),
		apiBody:     state.NewSignal(`{"theme":"dark"}`),
		apiResponse: state.NewSignal(""),
		apiError:    state.NewSignal(""),
	}
	if model.homeScreen() == nil {
		t.Fatal("GUI home screen was unavailable")
	}
	model.navigate(screenAPI)
	if model.screen != screenAPI || model.apiScreen() == nil {
		t.Fatal("generic API screen was not reachable from the GUI home screen")
	}
	model.sendAPIRequest()
	if gotMethod != "POST" || gotPath != "/api/v1/server/preferences" || gotBody != `{"theme":"dark"}` {
		t.Fatalf("API request = %q %q %q", gotMethod, gotPath, gotBody)
	}
	if model.apiResponse.Get() != `{"ok":true}` || model.apiError.Get() != "" {
		t.Fatalf("API result = %q, error %q", model.apiResponse.Get(), model.apiError.Get())
	}
}

func TestSetupConnectionCarriesDefaultServerChoice(t *testing.T) {
	var connected, saved Connection
	model := &guiState{
		options: Options{
			Language: "en",
			Connect: func(connection Connection) error {
				connected = connection
				return nil
			},
			SaveConnection: func(connection Connection) error {
				saved = connection
				return nil
			},
		},
		ui:             app.New(),
		status:         state.NewSignal(""),
		server:         state.NewSignal("https://server.example"),
		token:          state.NewSignal("own_example"),
		saveConfig:     state.NewSignal(true),
		setAsDefault:   state.NewSignal(true),
		startLogin:     state.NewSignal(false),
		setupConnected: true,
	}
	model.connect()
	if !connected.SetAsDefault || !saved.SetAsDefault || saved.ServerURL != connected.ServerURL || saved.Token != connected.Token {
		t.Fatalf("setup default choice was not preserved: connected=%#v saved=%#v", connected, saved)
	}
}

func TestUncheckingStartOnLoginUpdatesAutostartWithoutSavingConfig(t *testing.T) {
	var saved Connection
	called := false
	model := &guiState{
		options: Options{
			Language:     "en",
			StartOnLogin: true,
			Connect:      func(Connection) error { return nil },
			SaveConnection: func(connection Connection) error {
				called = true
				saved = connection
				return nil
			},
		},
		ui:             app.New(),
		status:         state.NewSignal(""),
		server:         state.NewSignal("https://server.example"),
		token:          state.NewSignal(""),
		saveConfig:     state.NewSignal(false),
		setAsDefault:   state.NewSignal(false),
		startLogin:     state.NewSignal(false),
		setupConnected: true,
	}
	model.connect()
	if !called {
		t.Fatal("disabling autostart did not invoke persistence callback")
	}
	if saved.SaveConfig || saved.StartOnLogin {
		t.Fatalf("autostart removal unexpectedly saved config or remained enabled: %#v", saved)
	}
	if model.screen != screenHome {
		t.Fatal("disabling autostart did not complete setup")
	}
}

func TestStartOnLoginFailureTurnsOptionOffAndWarns(t *testing.T) {
	model := &guiState{
		options: Options{
			Language: "es",
			Connect:  func(Connection) error { return nil },
			SaveConnection: func(Connection) error {
				return fmt.Errorf("%w: private startup path", ErrStartOnLoginFailed)
			},
		},
		ui:             app.New(),
		status:         state.NewSignal(""),
		server:         state.NewSignal("https://server.example"),
		token:          state.NewSignal(""),
		saveConfig:     state.NewSignal(true),
		setAsDefault:   state.NewSignal(false),
		startLogin:     state.NewSignal(true),
		setupConnected: true,
	}
	model.connect()
	if model.startLogin.Get() {
		t.Fatal("start-at-login remained enabled after its OS update failed")
	}
	if model.errorDialog == nil || !model.errorDialog.IsOpen() {
		t.Fatal("failed OS update did not show a warning dialog")
	}
	if model.screen != screenHome {
		t.Fatal("failed OS update prevented setup from completing")
	}
	warning := i18n.T("es", "client.setup.start_login_warning", nil)
	if model.dialogMessage != warning {
		t.Fatalf("warning dialog = %q, want localized message %q", model.dialogMessage, warning)
	}
	if strings.Contains(model.dialogMessage, "private startup path") || strings.Contains(model.dialogMessage, "automatic login startup update failed") {
		t.Fatalf("localized warning contains an untranslated diagnostic: %q", model.dialogMessage)
	}
}
