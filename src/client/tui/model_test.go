package tui

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/terminal"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestModelAcceptsFiveDigitZIPAndDisplaysLookup(t *testing.T) {
	model := NewModel("dark", func(code string) (string, error) {
		if code != "90210" {
			t.Fatalf("lookup ZIP = %q", code)
		}
		return "90210 Beverly Hills, CA", nil
	})
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	model = updated.(Model)
	for _, key := range []rune{'9', '0', '2', '1', '0'} {
		updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
		model = updated.(Model)
	}
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("valid ZIP did not start a lookup")
	}
	updated, _ = model.Update(command())
	if !strings.Contains(updated.(Model).View(), "Beverly Hills, CA") {
		t.Fatalf("lookup result missing from view: %s", updated.(Model).View())
	}
}

func TestRunMissingLookupUsesSelectedLanguage(t *testing.T) {
	err := Run(strings.NewReader(""), io.Discard, "dark", nil, Options{Language: "es"})
	if err == nil || err.Error() != "El controlador de búsqueda de códigos ZIP del cliente no está disponible." {
		t.Fatalf("Spanish missing lookup error = %v", err)
	}
}

func TestMenuHeaderShowsClientBannerLinesWithoutASCIIArt(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil }, "en")
	model.width = 70
	model.height = 24
	model.sizeMode = terminal.SizeModeCompact
	model.layout = GetLayoutConfig(model.sizeMode)
	model.bannerTitle = "zipcodes-cli · 1.2.3"
	model.bannerFancyTitle = "🚀 zipcodes-cli · 📦 1.2.3"
	model.bannerServer = "Server: https://api.example.test"
	model.bannerFancyServer = "📡 Server: https://api.example.test"
	model.bannerEmojis = true
	view := model.View()
	for _, expected := range []string{model.bannerFancyTitle, model.bannerFancyServer} {
		if !strings.Contains(view, expected) {
			t.Errorf("TUI header missing %q: %s", expected, view)
		}
	}
	if strings.Contains(view, "_____") {
		t.Fatalf("TUI header contains ASCII art: %s", view)
	}
	model.width = 59
	model.sizeMode = terminal.SizeModeMinimal
	model.layout = GetLayoutConfig(model.sizeMode)
	mediumView := model.View()
	if !strings.Contains(mediumView, model.bannerTitle) || strings.Contains(mediumView, "🚀") {
		t.Fatalf("medium TUI header does not use the no-icon layout: %s", mediumView)
	}
	apiView := model.viewAPI(70)
	if !strings.Contains(apiView, model.bannerTitle) || !strings.Contains(apiView, model.bannerServer) {
		t.Fatalf("TUI API screen omits shared banner header: %s", apiView)
	}
}

func TestSetupMissingCheckUsesSelectedLanguage(t *testing.T) {
	_, err := RunSetupWithOptions(strings.NewReader(""), io.Discard, "dark", nil, "es")
	if err == nil || err.Error() != i18n.T("es", "client.messages.system_error", nil) {
		t.Fatalf("Spanish missing setup check error = %v", err)
	}
}

func TestModelShowsValidationAndLookupErrors(t *testing.T) {
	model := NewModel("light", func(string) (string, error) {
		return "", errors.New("service unavailable")
	})
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	model = updated.(Model)
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command != nil || !strings.Contains(model.View(), "five-digit") {
		t.Fatalf("invalid ZIP state = %q", model.View())
	}
	model.input = "90210"
	updated, command = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if command == nil {
		t.Fatal("valid ZIP did not create lookup command")
	}
	updated, _ = updated.Update(command())
	if !strings.Contains(updated.(Model).View(), "service unavailable") {
		t.Fatalf("lookup error missing from view: %s", updated.(Model).View())
	}
}

func TestModelQuitAndViewBounds(t *testing.T) {
	model := NewModel("auto", func(string) (string, error) { return "", nil })
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if command == nil || updated.(Model).input != "" {
		t.Fatal("q on an empty prompt did not quit")
	}
	model.width = 400
	if strings.Contains(model.View(), strings.Repeat(" ", 200)) {
		t.Fatal("wide terminal caused an unbounded single-line layout")
	}
}

func TestRunRequiresLookup(t *testing.T) {
	if err := Run(strings.NewReader(""), io.Discard, "auto", nil); err == nil {
		t.Fatal("Run() accepted a nil lookup callback")
	}
}

func TestMenuTabAndShiftTabMoveFocusIncludingFilteredItems(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	model.menuIndex = 0
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(Model)
	if model.menuIndex != 1 {
		t.Fatalf("Tab focus index = %d, want 1", model.menuIndex)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	model = updated.(Model)
	if model.menuIndex != 0 {
		t.Fatalf("Shift+Tab focus index = %d, want 0", model.menuIndex)
	}
	model.searchActive = true
	model.searchQuery = "dataset"
	model.menuIndex = len(commandNames) - 1
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(Model)
	if model.searchActive || model.menuIndex != 6 {
		t.Fatalf("Tab from filter focus = active:%t index:%d, want filtered item 6", model.searchActive, model.menuIndex)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	model = updated.(Model)
	if model.menuIndex != len(commandNames)-1 {
		t.Fatalf("Shift+Tab filtered focus index = %d, want %d", model.menuIndex, len(commandNames)-1)
	}
}

func TestAPIScreenTabMovesThroughEveryFieldInBothDirections(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	model.screen = screenAPI
	for _, want := range []int{1, 2, 0} {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyTab})
		model = updated.(Model)
		if model.apiFocus != want {
			t.Fatalf("Tab focus = %d, want %d", model.apiFocus, want)
		}
	}
	for _, want := range []int{2, 1, 0} {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		model = updated.(Model)
		if model.apiFocus != want {
			t.Fatalf("Shift+Tab focus = %d, want %d", model.apiFocus, want)
		}
	}
}

func TestAPIConsoleRunsSafeRequestAndShowsResponse(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	model.apiRequest = func(method, path, body string) (string, error) {
		gotMethod, gotPath, gotBody = method, path, body
		return "HTTP 200\n{\"ok\":true}", nil
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'0'}})
	model = updated.(Model)
	model.apiMethod = http.MethodPost
	model.apiPath = "/api/v1/server/preferences"
	model.apiBody = `{"theme":"dark"}`
	model.apiFocus = 2
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil || !model.apiLoading {
		t.Fatal("valid API request did not start")
	}
	updated, _ = model.Update(command())
	model = updated.(Model)
	if gotMethod != http.MethodPost || gotPath != "/api/v1/server/preferences" || gotBody != `{"theme":"dark"}` {
		t.Fatalf("request = %q %q %q", gotMethod, gotPath, gotBody)
	}
	if !strings.Contains(model.View(), `"ok":true`) || model.apiLoading {
		t.Fatalf("response was not rendered: %s", model.View())
	}
}

func TestProjectCommandsHaveTUIViewsAndInvokeHandlers(t *testing.T) {
	menuModel := NewModel("dark", func(string) (string, error) { return "", nil })
	menu := menuModel.viewMenu(100)
	for _, command := range commandNames {
		label := i18n.T("en", "client.commands."+command, nil)
		if !strings.Contains(menu, label) {
			t.Errorf("TUI menu is missing command %q (%q)", command, label)
		}
	}
	inputs := []string{"90210", "Beverly Hills", "90210 10", "Beverly Hills", "CA", "902", "", "", ""}
	for index, commandName := range commandNames {
		var gotCommand, gotInput string
		model := NewModel("dark", func(string) (string, error) { return "", nil })
		model.commandRequest = func(command, input string) (string, error) {
			gotCommand, gotInput = command, input
			return "ok: " + command, nil
		}
		model.commandIndex = index
		model.screen = screenCommand
		model.commandInput = inputs[index]
		updated, request := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
		model = updated.(Model)
		if request == nil {
			t.Fatalf("command %q did not create a request", commandName)
		}
		updated, _ = model.Update(request())
		model = updated.(Model)
		if gotCommand != commandName || gotInput != inputs[index] || !strings.Contains(model.View(), "ok: "+commandName) {
			t.Errorf("command screen %q dispatched %q %q and view %q", commandName, gotCommand, gotInput, model.View())
		}
	}
}

func TestProjectCommandValidationErrorsAreVisible(t *testing.T) {
	tests := []struct {
		name    string
		command string
		handler CommandRequestFunc
		want    string
	}{
		{
			name:    "required input",
			command: "search",
			handler: func(string, string) (string, error) { return "", nil },
			want:    i18n.T("en", "client.command.input_required", nil),
		},
		{
			name:    "missing handler",
			command: "stats",
			want:    i18n.T("en", "client.command.handler_missing", nil),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			model := NewModel("dark", func(string) (string, error) { return "", nil })
			model.commandRequest = test.handler
			model.commandIndex = slices.Index(commandNames, test.command)
			model.screen = screenCommand
			updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
			model = updated.(Model)
			if !strings.Contains(model.View(), test.want) {
				t.Fatalf("command validation message %q is not visible: %s", test.want, model.View())
			}
		})
	}
}

func TestProjectCommandMenuAndScreenUseSelectedLanguage(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil }, "fr")
	menu := model.viewMenu(100)
	if !strings.Contains(menu, i18n.T("fr", "client.commands.lookup", nil)) || strings.Contains(menu, "ZIP lookup") {
		t.Fatalf("French command menu is not localized: %s", menu)
	}
	model.screen = screenCommand
	model.commandIndex = 1
	screen := model.viewCommand(100)
	if !strings.Contains(screen, i18n.T("fr", "client.commands.search", nil)) || !strings.Contains(screen, i18n.T("fr", "client.command.input", nil)) {
		t.Fatalf("French command screen is not localized: %s", screen)
	}
}

func TestProjectCommandStringsAreTranslatedInEverySupportedLocale(t *testing.T) {
	for _, language := range []string{"es", "fr", "de", "it", "ar"} {
		for _, key := range []string{"client.commands.lookup", "client.command.input", "client.menu.hint", "client.menu.help_title"} {
			if got, english := i18n.T(language, key, nil), i18n.T("en", key, nil); got == english {
				t.Errorf("%s translation %q fell back to English: %q", language, key, got)
			}
		}
	}
}

func TestMenuSearchHelpAndResponsiveLayout(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	updated, _ := model.Update(tea.WindowSizeMsg{Width: 30, Height: 8})
	model = updated.(Model)
	if model.sizeMode != terminal.SizeModeMicro || model.layout.ShowBorders {
		t.Fatalf("small terminal layout = mode %v, borders %v", model.sizeMode, model.layout.ShowBorders)
	}
	if view := model.View(); strings.Contains(view, "╭") || strings.Contains(view, "╮") {
		t.Fatalf("micro layout rendered borders: %s", view)
	}
	updated, _ = model.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	model = updated.(Model)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	model = updated.(Model)
	for _, character := range "state" {
		updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{character}})
		model = updated.(Model)
	}
	view := model.View()
	if !strings.Contains(view, i18n.T("en", "client.commands.state", nil)) || strings.Contains(view, i18n.T("en", "client.commands.random", nil)) {
		t.Fatalf("command search did not filter the menu: %s", view)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	model = updated.(Model)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	model = updated.(Model)
	if !strings.Contains(model.View(), i18n.T("en", "client.menu.help_title", nil)) {
		t.Fatalf("? did not show keyboard help: %s", model.View())
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if updated.(Model).screen != screenMenu {
		t.Fatal("Escape did not return from keyboard help to the menu")
	}
}

func TestMenuOpensTheSelectedCommandInHelpOrder(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(Model)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != screenCommand || commandNames[model.commandIndex] != "search" {
		t.Fatalf("second menu item opened command %q on screen %v", commandNames[model.commandIndex], model.screen)
	}
}

func TestTUIInputAcceptsUnicodeAndBackspaceRemovesWholeRunes(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	model.screen = screenCommand
	model.commandIndex = 1
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'é'}})
	model = updated.(Model)
	if model.commandInput != "é" {
		t.Fatalf("Unicode command input = %q", model.commandInput)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	model = updated.(Model)
	if model.commandInput != "" {
		t.Fatalf("Unicode command input after backspace = %q", model.commandInput)
	}
	model.screen = screenAPI
	model.apiFocus = 2
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'ñ'}})
	model = updated.(Model)
	if model.apiBody != "ñ" {
		t.Fatalf("Unicode API body input = %q", model.apiBody)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if got := updated.(Model).apiBody; got != "" {
		t.Fatalf("Unicode API body after backspace = %q", got)
	}
}

func TestAPIConsoleUsesSelectedLanguage(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil }, "fr")
	menu := model.viewMenu(80)
	if !strings.Contains(menu, "Choisissez une opération") || !strings.Contains(menu, "Console API") {
		t.Fatalf("French menu labels are missing: %s", menu)
	}
	model.screen = screenAPI
	api := model.viewAPI(80)
	if !strings.Contains(api, "Méthode\u202f:") || !strings.Contains(api, "Corps JSON") {
		t.Fatalf("French API labels are missing: %s", api)
	}
}

func TestAPIConsoleShowsRequestErrorsAndRejectsUnsafeInput(t *testing.T) {
	model := NewModel("dark", func(string) (string, error) { return "", nil })
	model.screen = screenAPI
	model.apiRequest = func(string, string, string) (string, error) {
		return "server says no\x1b[31m", errors.New("request failed\x1b[2J")
	}
	model.apiFocus = 2
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	updated, _ = model.Update(command())
	model = updated.(Model)
	if strings.Contains(model.View(), "\x1b") || !strings.Contains(model.View(), "request failed") || !strings.Contains(model.View(), "server says no") {
		t.Fatalf("unsafe response/error rendering: %q", model.View())
	}

	for _, input := range []struct{ method, path, body string }{
		{http.MethodGet, "https://example.test/api/v1/zipcodes/90210", ""},
		{http.MethodGet, "//example.test/api/v1/zipcodes/90210", ""},
		{http.MethodGet, "/api/v1/../admin", ""},
		{http.MethodPost, "/api/v1/items", `{`},
		{"TRACE", "/api/v1/items", ""},
	} {
		if err := validateAPIConsoleRequest(input.method, input.path, input.body); err == nil {
			t.Errorf("unsafe request accepted: %#v", input)
		}
	}
	if err := validateAPIConsoleRequest(http.MethodGet, "/api/v1/../admin", "", "es"); err == nil || err.Error() != "La ruta no puede contener segmentos de punto." {
		t.Fatalf("Spanish dot-segment validation = %v", err)
	}
}

func TestSetupModelValidatesAndTestsConnection(t *testing.T) {
	var checkedServer, checkedToken string
	model := NewSetupModel("dark", func(server, token string) error {
		checkedServer, checkedToken = server, token
		return nil
	})
	for _, character := range "https://api.example.test" {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{character}})
		model = updated.(SetupModel)
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(SetupModel)
	for _, character := range "own_example" {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{character}})
		model = updated.(SetupModel)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(SetupModel)
	if !model.saveConfig {
		t.Fatal("setup save option should default to checked")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(SetupModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	model = updated.(SetupModel)
	if !model.setAsDefault {
		t.Fatal("space did not enable the default server option")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(SetupModel)
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(SetupModel)
	if command == nil {
		t.Fatal("valid setup did not start its connection check")
	}
	updated, quit := model.Update(command())
	model = updated.(SetupModel)
	if quit == nil || checkedServer != model.result.Server || checkedToken != model.result.Token || !model.result.SaveConfig || !model.result.SetAsDefault {
		t.Fatalf("setup result/check mismatch: result=%#v checked=%q/%q", model.result, checkedServer, checkedToken)
	}
}

func TestSetupShiftTabMovesFocusBackwardAndWraps(t *testing.T) {
	model := NewSetupModel("dark", func(string, string) error { return nil })
	for _, want := range []int{3, 2, 1, 0} {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		model = updated.(SetupModel)
		if model.focus != want {
			t.Fatalf("Shift+Tab setup focus = %d, want %d", model.focus, want)
		}
	}
}

func TestSetupCheckboxFocusHighlightsOnlyFocusedControl(t *testing.T) {
	model := NewSetupModel("dark", func(string, string) error { return nil })
	model.styles.Selected = lipgloss.NewStyle().SetString("selected")
	model.styles.Muted = lipgloss.NewStyle().SetString("muted")
	model.focus = 2
	saveFocused := model.View()
	model.focus = 3
	defaultFocused := model.View()
	if !strings.Contains(saveFocused, "selected") || !strings.Contains(saveFocused, "muted") || strings.Count(saveFocused, "selected") != 1 {
		t.Fatalf("save-config focus did not highlight only its checkbox: %s", saveFocused)
	}
	if !strings.Contains(defaultFocused, "selected") || !strings.Contains(defaultFocused, "muted") || strings.Count(defaultFocused, "selected") != 1 {
		t.Fatalf("set-default focus did not highlight only its checkbox: %s", defaultFocused)
	}
}

func TestSetupModelRejectsInvalidServerAndCancels(t *testing.T) {
	model := NewSetupModel("auto", func(string, string) error { return nil })
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(SetupModel)
	if command != nil || !strings.Contains(model.View(), "absolute HTTP or HTTPS") {
		t.Fatalf("invalid server was not rejected: %s", model.View())
	}
	updated, command = model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if command == nil || !updated.(SetupModel).cancel {
		t.Fatal("Escape did not cancel setup")
	}
}
