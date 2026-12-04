//go:build gui && (linux || darwin || windows)

package gui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode"

	"github.com/apimgr/zipcodes/src/common/display"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/checkbox"
	"github.com/gogpu/ui/core/dialog"
	"github.com/gogpu/ui/core/textfield"
	"github.com/gogpu/ui/desktop"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/widget"
)

type screen int

const (
	screenHome screen = iota
	screenLookup
	screenAPI
	screenSetup
	screenProjectCommand
)

type guiState struct {
	options        Options
	window         *gogpu.App
	ui             *app.App
	layout         guiLayout
	screen         screen
	mu             sync.Mutex
	closed         bool
	setupCancelled bool
	setupConnected bool

	status        state.Signal[string]
	zip           state.Signal[string]
	lookupText    state.Signal[string]
	server        state.Signal[string]
	token         state.Signal[string]
	apiMethod     state.Signal[string]
	apiPath       state.Signal[string]
	apiBody       state.Signal[string]
	apiResponse   state.Signal[string]
	apiError      state.Signal[string]
	command       state.Signal[string]
	commandArg    state.Signal[string]
	commandResult state.Signal[string]
	errorDialog   *dialog.Widget
	dialogMessage string
	saveConfig    state.Signal[bool]
	setAsDefault  state.Signal[bool]
	startLogin    state.Signal[bool]
}

var zipCommands = []string{"lookup", "search", "nearby", "city", "state", "autocomplete", "stats", "random", "dataset"}

type guiLayout struct {
	Mode      string
	Columns   int
	Sidebar   bool
	SidebarW  int
	FontScale float64
	MinWidth  int
	MinHeight int
}

func calculateGUILayout(width, height int, dpi float64) guiLayout {
	if dpi <= 0 {
		dpi = 1
	}
	scale := dpi
	base := guiLayout{Mode: "mobile", Columns: 1, FontScale: scale, MinWidth: int(800 * scale), MinHeight: int(600 * scale)}
	switch {
	case width >= 3840:
		base.Mode, base.Columns, base.Sidebar, base.SidebarW = "dashboard", 4, true, int(300*scale)
	case width >= 2560:
		base.Mode, base.Columns, base.Sidebar, base.SidebarW = "wide", 3, true, int(280*scale)
	case width >= 1920:
		base.Mode, base.Columns, base.Sidebar, base.SidebarW = "standard", 2, true, int(250*scale)
	case width >= 1280:
		base.Mode, base.Sidebar, base.SidebarW = "compact", true, int(200*scale)
	}
	if height < base.MinHeight {
		base.Mode, base.Columns, base.Sidebar = "mobile", 1, false
	}
	return base
}

func IsGUIAvailable() bool {
	environment := display.DetectDisplayEnv()
	return environment.HasDisplay && !environment.IsSSH && !environment.IsMosh
}

func defaultWindowTitle(language string) string {
	return i18n.T(language, "client.menu.title", nil)
}

func Run(options Options) error {
	if options.Lookup == nil {
		return errors.New(i18n.T(options.Language, "client.messages.lookup_handler_unavailable", nil))
	}
	if options.Title == "" {
		options.Title = defaultWindowTitle(options.Language)
	}
	initialScreen := screenHome
	if options.SetupMode {
		initialScreen = screenSetup
	}
	window := gogpu.NewApp(gogpu.DefaultConfig().WithTitle(options.Title).WithSize(960, 720).WithMinSize(800, 600))
	ui := app.New(
		app.WithWindowProvider(window),
		app.WithPlatformProvider(window),
		app.WithEventSource(window.EventSource()),
		app.WithTheme(systemTheme()),
	)
	model := &guiState{
		options:       options,
		window:        window,
		ui:            ui,
		layout:        calculateGUILayout(960, 720, window.ScaleFactor()),
		screen:        initialScreen,
		status:        state.NewSignal(""),
		zip:           state.NewSignal(""),
		lookupText:    state.NewSignal(i18n.T(options.Language, "zipcodes.zip_code", nil)),
		server:        state.NewSignal(options.ServerURL),
		token:         state.NewSignal(options.Token),
		apiMethod:     state.NewSignal(http.MethodGet),
		apiPath:       state.NewSignal("/api/v1/zipcodes/90210"),
		apiBody:       state.NewSignal(""),
		apiResponse:   state.NewSignal(""),
		apiError:      state.NewSignal(""),
		command:       state.NewSignal("lookup"),
		commandArg:    state.NewSignal(""),
		commandResult: state.NewSignal(""),
		saveConfig:    state.NewSignal(true),
		setAsDefault:  state.NewSignal(false),
		startLogin:    state.NewSignal(options.StartOnLogin),
	}
	window.OnResize(func(width, height int) {
		model.layout = calculateGUILayout(width, height, window.ScaleFactor())
		model.render()
	})
	model.render()
	if err := desktop.Run(window, ui); err != nil {
		return err
	}
	if model.setupCancelled {
		if options.OnCancel != nil {
			options.OnCancel()
		}
		return ErrSetupCancelled
	}
	return nil
}

func (model *guiState) render() {
	var root *primitives.BoxWidget
	switch model.screen {
	case screenSetup:
		root = model.setupScreen()
	case screenLookup:
		root = model.lookupScreen()
	case screenAPI:
		root = model.apiScreen()
	case screenProjectCommand:
		root = model.projectCommandScreen()
	default:
		root = model.homeScreen()
	}
	model.ui.SetRoot(root)
}

func (model *guiState) homeScreen() *primitives.BoxWidget {
	items := make([]widget.Widget, 0, len(zipCommands))
	for _, command := range zipCommands {
		name := command
		label := i18n.T(model.options.Language, "client.commands."+name, nil)
		items = append(items, primitives.Box(button.New(button.TextOpt(label), button.OnClick(func() {
			model.command.Set(name)
			model.commandArg.Set("")
			model.commandResult.Set("")
			model.navigate(screenProjectCommand)
		}))))
	}
	items = append(items, primitives.Box(button.New(button.TextOpt(i18n.T(model.options.Language, "client.menu.api", nil)), button.OnClick(func() { model.navigate(screenAPI) }))))
	menu := make([]widget.Widget, 0, model.layout.Columns)
	columns := model.layout.Columns
	if columns < 1 {
		columns = 1
	}
	for column := 0; column < columns; column++ {
		columnItems := make([]widget.Widget, 0, (len(items)+columns-1)/columns)
		for index := column; index < len(items); index += columns {
			columnItems = append(columnItems, items[index])
		}
		menu = append(menu, primitives.Box(columnItems...).Gap(guiSpacing(12, model.layoutScale())))
	}
	scale := model.layout.FontScale
	if scale <= 0 {
		scale = 1
	}
	children := []widget.Widget{
		primitives.Text(model.options.Title).FontSize(float32(30 * scale)).Bold(),
		primitives.Text(i18n.T(model.options.Language, "client.menu.choose", nil)),
		statusText(model.status),
	}
	if !model.layout.Sidebar {
		children = append(children,
			primitives.Text(i18n.T(model.options.Language, "client.setup.server", nil)),
			primitives.Text(model.options.ServerURL),
			button.New(button.TextOpt(i18n.T(model.options.Language, "common.edit", nil)), button.OnClick(func() { model.navigate(screenSetup) })),
		)
	}
	menuLayout := widget.Widget(primitives.HBox(menu...).Gap(guiSpacing(20, scale)))
	if model.layout.Sidebar {
		sidebar := primitives.Box(
			primitives.Text(i18n.T(model.options.Language, "client.setup.server", nil)).Bold(),
			primitives.Text(model.options.ServerURL),
			button.New(button.TextOpt(i18n.T(model.options.Language, "common.edit", nil)), button.OnClick(func() { model.navigate(screenSetup) })),
		).Padding(guiSpacing(16, scale)).Gap(guiSpacing(12, scale))
		menuLayout = primitives.HBox(menuLayout, sidebar).Gap(guiSpacing(24, scale))
	}
	children = append(children, menuLayout)
	return primitives.Box(children...).Padding(guiSpacing(28, scale)).Gap(guiSpacing(16, scale))
}

func guiSpacing(base int, scale float64) float32 {
	if scale < 1 {
		scale = 1
	}
	if scale > 2 {
		scale = 2
	}
	return float32(float64(base) * scale)
}

func (model *guiState) layoutScale() float64 {
	if model.layout.FontScale <= 0 {
		return 1
	}
	return model.layout.FontScale
}

func (model *guiState) projectCommandScreen() *primitives.BoxWidget {
	command := model.command.Get()
	needsInput := command != "stats" && command != "random" && command != "dataset"
	children := []widget.Widget{
		button.New(button.TextOpt(i18n.T(model.options.Language, "nav.home", nil)), button.OnClick(func() { model.navigate(screenHome) })),
		primitives.Text(i18n.T(model.options.Language, "client.commands."+command, nil)).FontSize(float32(26 * model.layoutScale())).Bold(),
	}
	if needsInput {
		children = append(children, textfield.New(
			textfield.Placeholder(i18n.T(model.options.Language, "client.command.input", nil)),
			textfield.ValueSignal(model.commandArg),
			textfield.A11yLabel(i18n.T(model.options.Language, "client.command.input", nil)),
		))
	}
	children = append(children,
		button.New(button.TextOpt(i18n.T(model.options.Language, "common.submit", nil)), button.OnClick(model.runProjectCommand)),
		statusText(model.commandResult), statusText(model.status),
	)
	return primitives.Box(children...).Padding(guiSpacing(28, model.layoutScale())).Gap(guiSpacing(14, model.layoutScale()))
}

func (model *guiState) runProjectCommand() {
	if model.options.CommandRequest == nil {
		model.showError(i18n.T(model.options.Language, "client.command.handler_missing", nil))
		return
	}
	result, err := model.options.CommandRequest(model.command.Get(), model.commandArg.Get())
	if err != nil {
		model.showError(safeText(err.Error(), 2048, model.options.Language))
		return
	}
	model.commandResult.Set(result)
	model.render()
}

func (model *guiState) lookupScreen() *primitives.BoxWidget {
	field := textfield.New(
		textfield.Placeholder("90210"),
		textfield.ValueSignal(model.zip),
		textfield.MaxLength(5),
		textfield.A11yLabel(i18n.T(model.options.Language, "zipcodes.zip_code", nil)),
	)
	return primitives.Box(
		button.New(button.TextOpt(i18n.T(model.options.Language, "nav.home", nil)), button.OnClick(func() { model.navigate(screenHome) })),
		primitives.Text(i18n.T(model.options.Language, "zipcodes.title", nil)).FontSize(float32(26*model.layoutScale())).Bold(),
		primitives.Text(i18n.T(model.options.Language, "client.lookup.hint", nil)),
		field,
		button.New(button.TextOpt(i18n.T(model.options.Language, "zipcodes.search_button", nil)), button.OnClick(model.lookup)),
		primitives.Text(i18n.T(model.options.Language, "zipcodes.results", nil)),
		statusText(model.lookupText),
		statusText(model.status),
	).Padding(guiSpacing(28, model.layoutScale())).Gap(guiSpacing(14, model.layoutScale()))
}

func (model *guiState) apiScreen() *primitives.BoxWidget {
	method := textfield.New(
		textfield.Placeholder("GET, POST, PUT, PATCH, DELETE"),
		textfield.ValueSignal(model.apiMethod),
		textfield.A11yLabel(i18n.T(model.options.Language, "client.api.method", nil)),
	)
	path := textfield.New(
		textfield.Placeholder("/api/v1/zipcodes/90210"),
		textfield.ValueSignal(model.apiPath),
		textfield.A11yLabel(i18n.T(model.options.Language, "client.api.path", nil)),
	)
	body := textfield.New(
		textfield.Placeholder(i18n.T(model.options.Language, "client.api.body", nil)),
		textfield.ValueSignal(model.apiBody),
		textfield.A11yLabel(i18n.T(model.options.Language, "client.api.body", nil)),
	)
	return primitives.Box(
		button.New(button.TextOpt(i18n.T(model.options.Language, "nav.home", nil)), button.OnClick(func() { model.navigate(screenHome) })),
		primitives.Text(i18n.T(model.options.Language, "client.menu.api", nil)).FontSize(float32(26*model.layoutScale())).Bold(),
		primitives.Text(i18n.T(model.options.Language, "client.api.description", nil)),
		primitives.Text(i18n.T(model.options.Language, "client.api.method", nil)), method,
		primitives.Text(i18n.T(model.options.Language, "client.api.path", nil)), path,
		primitives.Text(i18n.T(model.options.Language, "client.api.body", nil)), body,
		button.New(button.TextOpt(i18n.T(model.options.Language, "common.submit", nil)), button.OnClick(model.sendAPIRequest)),
		primitives.Text(i18n.T(model.options.Language, "client.api.response", nil)), statusText(model.apiResponse),
		statusText(model.apiError),
	).Padding(guiSpacing(28, model.layoutScale())).Gap(guiSpacing(12, model.layoutScale()))
}

func (model *guiState) setupScreen() *primitives.BoxWidget {
	server := textfield.New(
		textfield.Placeholder("https://server.example"),
		textfield.ValueSignal(model.server),
		textfield.OnChange(func(string) { model.setupConnected = false }),
		textfield.A11yLabel(i18n.T(model.options.Language, "client.setup.server", nil)),
	)
	token := textfield.New(
		textfield.Placeholder(i18n.T(model.options.Language, "client.setup.token", nil)),
		textfield.ValueSignal(model.token),
		textfield.OnChange(func(string) { model.setupConnected = false }),
		textfield.InputTypeOpt(textfield.TypePassword),
		textfield.A11yLabel(i18n.T(model.options.Language, "client.setup.token", nil)),
	)
	return primitives.Box(
		primitives.Text(i18n.T(model.options.Language, "client.setup.welcome", nil)).FontSize(float32(26*model.layoutScale())).Bold(),
		primitives.Text(i18n.T(model.options.Language, "client.setup.server", nil)), server,
		primitives.Text(i18n.T(model.options.Language, "client.setup.token", nil)), token,
		checkbox.New(checkbox.LabelOpt(i18n.T(model.options.Language, "client.setup.save", nil)), checkbox.CheckedSignal(model.saveConfig)),
		checkbox.New(checkbox.LabelOpt(i18n.T(model.options.Language, "client.setup.set_default", nil)), checkbox.CheckedSignal(model.setAsDefault)),
		checkbox.New(checkbox.LabelOpt(i18n.T(model.options.Language, "client.setup.start_login", nil)), checkbox.CheckedSignal(model.startLogin)),
		button.New(button.TextOpt(i18n.T(model.options.Language, "client.setup.test", nil)), button.OnClick(model.testConnection)),
		statusText(model.status),
		primitives.HBox(
			button.New(button.TextOpt(i18n.T(model.options.Language, "client.setup.cancel", nil)), button.OnClick(model.cancel)),
			button.New(button.TextOpt(i18n.T(model.options.Language, "client.setup.connect", nil)), button.OnClick(model.connect)),
		).Gap(12),
	).Padding(guiSpacing(28, model.layoutScale())).Gap(guiSpacing(14, model.layoutScale()))
}

func statusText(signal state.Signal[string]) *primitives.TextWidget {
	return primitives.Text("").ContentSignal(signal)
}

func (model *guiState) navigate(next screen) {
	model.screen = next
	model.status.Set("")
	model.render()
}

func (model *guiState) lookup() {
	code := strings.TrimSpace(model.zip.Get())
	if len(code) != 5 || !asciiDigits(code) {
		model.showError(i18n.T(model.options.Language, "zipcodes.invalid_zip", nil))
		return
	}
	result, err := model.options.Lookup(code)
	if err != nil {
		model.showError(safeText(err.Error(), 2048, model.options.Language))
		return
	}
	model.lookupText.Set(safeText(result, 16*1024, model.options.Language))
}

func (model *guiState) sendAPIRequest() {
	method := strings.ToUpper(strings.TrimSpace(model.apiMethod.Get()))
	path := strings.TrimSpace(model.apiPath.Get())
	body := model.apiBody.Get()
	if err := validateAPIRequest(method, path, body, model.options.Language); err != nil {
		model.showError(err.Error())
		model.apiResponse.Set("")
		return
	}
	if model.options.APIRequest == nil {
		model.showError(i18n.T(model.options.Language, "client.api.handler_missing", nil))
		model.apiResponse.Set("")
		return
	}
	model.apiError.Set("")
	model.apiResponse.Set(i18n.T(model.options.Language, "client.api.loading", nil))
	response, err := model.options.APIRequest(method, path, body)
	if err != nil {
		model.showError(safeText(err.Error(), 2048, model.options.Language))
		model.apiResponse.Set("")
		return
	}
	model.apiResponse.Set(safeText(response, 32*1024, model.options.Language))
}

func (model *guiState) testConnection() {
	serverURL := strings.TrimSpace(model.server.Get())
	if err := validateServerURL(serverURL, model.options.Language); err != nil {
		model.showError(err.Error())
		return
	}
	if model.options.TestConnection == nil {
		model.showError(i18n.T(model.options.Language, "client.setup.callback_missing", nil))
		return
	}
	model.status.Set(i18n.T(model.options.Language, "client.api.loading", nil))
	if err := model.options.TestConnection(serverURL, model.token.Get()); err != nil {
		model.setupConnected = false
		model.showError(i18n.T(model.options.Language, "client.setup.connection_failed", map[string]any{"message": safeText(err.Error(), 2048, model.options.Language)}))
		return
	}
	model.setupConnected = true
	model.status.Set(i18n.T(model.options.Language, "client.setup.test_succeeded", nil))
}

func (model *guiState) connect() {
	serverURL := strings.TrimSpace(model.server.Get())
	if err := validateServerURL(serverURL, model.options.Language); err != nil {
		model.showError(err.Error())
		return
	}
	if !model.setupConnected {
		model.showError(i18n.T(model.options.Language, "client.setup.test_required", nil))
		return
	}
	connection := Connection{
		ServerURL:    serverURL,
		Token:        model.token.Get(),
		SaveConfig:   model.saveConfig.Get(),
		SetAsDefault: model.setAsDefault.Get(),
		StartOnLogin: model.startLogin.Get(),
	}
	if model.options.Connect == nil {
		model.showError(i18n.T(model.options.Language, "client.setup.callback_missing", nil))
		return
	}
	if err := model.options.Connect(connection); err != nil {
		model.showError(i18n.T(model.options.Language, "client.setup.connect_failed", map[string]any{"message": safeText(err.Error(), 2048, model.options.Language)}))
		return
	}
	persistRequired := connection.SaveConfig || connection.StartOnLogin || model.options.StartOnLogin != connection.StartOnLogin
	if persistRequired && model.options.SaveConnection == nil {
		model.showError(i18n.T(model.options.Language, "client.setup.save_missing", nil))
		return
	}
	if model.options.SaveConnection != nil && persistRequired {
		if err := model.options.SaveConnection(connection); err != nil {
			if errors.Is(err, ErrStartOnLoginFailed) {
				model.startLogin.Set(false)
				model.showWarning(i18n.T(model.options.Language, "client.setup.start_login_warning", nil))
			} else {
				model.showError(i18n.T(model.options.Language, "client.setup.save_failed", map[string]any{"message": safeText(err.Error(), 2048, model.options.Language)}))
				return
			}
		}
	}
	model.setupConnected = true
	model.options.ServerURL = connection.ServerURL
	model.options.Token = connection.Token
	model.setupConnected = false
	model.screen = screenHome
	model.status.Set(i18n.T(model.options.Language, "client.setup.connected", nil))
	model.render()
}

func (model *guiState) showError(message string) {
	model.status.Set(message)
	model.showDialog(i18n.T(model.options.Language, "common.error", nil), message)
}

func (model *guiState) showWarning(message string) {
	model.showDialog(i18n.T(model.options.Language, "common.warning", nil), message)
}

func (model *guiState) showDialog(title, message string) {
	model.dialogMessage = message
	alert := dialog.New(
		dialog.Title(title),
		dialog.Content(primitives.Text(message)),
		dialog.Actions(dialog.Action{
			Label:   i18n.T(model.options.Language, "common.close", nil),
			Variant: dialog.VariantFilled,
			Default: true,
		}),
		dialog.DismissibleOpt(false),
		dialog.EscapeToCloseOpt(true),
	)
	model.errorDialog = alert
	alert.Show(model.ui.Window().Context())
}

func (model *guiState) cancel() {
	model.setupCancelled = true
	model.close()
}

func (model *guiState) close() {
	model.mu.Lock()
	defer model.mu.Unlock()
	if model.closed {
		return
	}
	model.closed = true
	model.window.Quit()
}

func validateServerURL(value, language string) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return errors.New(i18n.T(language, "client.setup.invalid_server", nil))
	}
	return nil
}

func validateAPIRequest(method, path, body, language string) error {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return errors.New(i18n.T(language, "client.api.invalid_method", nil))
	}
	parsed, err := url.ParseRequestURI(path)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" || !strings.HasPrefix(parsed.Path, "/api/") {
		return errors.New(i18n.T(language, "client.api.invalid_path", nil))
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return errors.New(i18n.T(language, "client.api.invalid_path", nil))
		}
	}
	if strings.TrimSpace(body) != "" && !json.Valid([]byte(body)) {
		return errors.New(i18n.T(language, "client.api.invalid_body", nil))
	}
	return nil
}

func asciiDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func safeText(value string, limit int, languages ...string) string {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	var clean strings.Builder
	for _, character := range value {
		if character == '\n' || character == '\r' || character == '\t' || !unicode.IsControl(character) {
			clean.WriteRune(character)
		}
		if clean.Len() >= limit {
			clean.WriteString("\n" + i18n.T(language, "client.api.truncated", nil))
			break
		}
	}
	return clean.String()
}
