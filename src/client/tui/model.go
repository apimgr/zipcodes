package tui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"unicode"

	"github.com/apimgr/zipcodes/src/common/i18n"
	outpututil "github.com/apimgr/zipcodes/src/common/output"
	"github.com/apimgr/zipcodes/src/common/terminal"
	"github.com/apimgr/zipcodes/src/common/theme"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type LookupFunc func(string) (string, error)

type (
	APIRequestFunc     func(method, path, body string) (response string, err error)
	CommandRequestFunc func(command, input string) (response string, err error)
)

type screen int

const (
	screenMenu screen = iota
	screenLookup
	screenAPI
	screenCommand
	screenHelp
)

type Model struct {
	lookup            LookupFunc
	apiRequest        APIRequestFunc
	commandRequest    CommandRequestFunc
	screen            screen
	menuIndex         int
	commandIndex      int
	searchQuery       string
	searchActive      bool
	commandInput      string
	input             string
	result            string
	message           string
	width             int
	height            int
	sizeMode          terminal.SizeMode
	layout            LayoutConfig
	language          string
	apiMethod         string
	apiPath           string
	apiBody           string
	apiFocus          int
	apiResponse       string
	apiError          string
	apiLoading        bool
	asciiOnly         bool
	bannerTitle       string
	bannerFancyTitle  string
	bannerServer      string
	bannerFancyServer string
	bannerEmojis      bool
	styles            TUIStyles
}

type lookupFinishedMsg struct {
	result string
	err    error
}

type apiRequestFinishedMsg struct {
	response string
	err      error
}

type TUIStyles struct {
	Base     lipgloss.Style
	Title    lipgloss.Style
	Selected lipgloss.Style
	Error    lipgloss.Style
	Success  lipgloss.Style
	Warning  lipgloss.Style
	Muted    lipgloss.Style
	Border   lipgloss.Style
}

func StylesFromTerminalPalette(palette theme.TerminalPalette, colorEnabled ...bool) TUIStyles {
	if len(colorEnabled) > 0 && !colorEnabled[0] {
		return TUIStyles{
			Base:     lipgloss.NewStyle(),
			Title:    lipgloss.NewStyle().Bold(true),
			Selected: lipgloss.NewStyle().Underline(true),
			Error:    lipgloss.NewStyle().Bold(true),
			Success:  lipgloss.NewStyle().Bold(true),
			Warning:  lipgloss.NewStyle().Bold(true),
			Muted:    lipgloss.NewStyle(),
			Border:   lipgloss.NewStyle(),
		}
	}
	return TUIStyles{
		Base:     lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Foreground)),
		Title:    lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Primary)).Bold(true),
		Selected: lipgloss.NewStyle().Reverse(true),
		Error:    lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Error)),
		Success:  lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Success)),
		Warning:  lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Warning)),
		Muted:    lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Muted)),
		Border:   lipgloss.NewStyle().BorderForeground(lipgloss.Color(palette.Border)),
	}
}

func NewModel(themeMode string, lookup LookupFunc, language ...string) Model {
	code := "en"
	if len(language) > 0 && i18n.IsSupported(language[0]) {
		code = language[0]
	}
	size := terminal.GetTerminalSize()
	return Model{lookup: lookup, language: code, screen: screenMenu, apiMethod: http.MethodGet, apiPath: "/api/v1/zipcodes/90210", width: size.Cols, height: size.Rows, sizeMode: size.Mode, layout: GetLayoutConfig(size.Mode), styles: StylesFromTerminalPalette(theme.GetTerminalPalette(themeMode))}
}

type Options struct {
	Language          string
	ColorMode         string
	BannerTitle       string
	BannerFancyTitle  string
	BannerServer      string
	BannerFancyServer string
	BannerEmojis      bool
	Mouse             bool
	Unicode           bool
	APIRequest        APIRequestFunc
	CommandRequest    CommandRequestFunc
}

func Run(input io.Reader, output io.Writer, themeMode string, lookup LookupFunc, options ...Options) error {
	option := Options{Language: "en", ColorMode: "auto", Mouse: true, Unicode: true}
	if len(options) > 0 {
		option = options[0]
	}
	if lookup == nil {
		return errors.New(i18n.T(option.Language, "client.messages.lookup_handler_unavailable", nil))
	}
	colorEnabled := outpututil.ColorEnabledWithSetting(nil, "", option.ColorMode, output, os.Getenv("NO_COLOR"), os.Getenv("TERM"))
	model := NewModel(themeMode, lookup, option.Language)
	model.apiRequest = option.APIRequest
	model.commandRequest = option.CommandRequest
	model.bannerTitle = option.BannerTitle
	model.bannerFancyTitle = option.BannerFancyTitle
	model.bannerServer = option.BannerServer
	model.bannerFancyServer = option.BannerFancyServer
	model.bannerEmojis = option.BannerEmojis
	model.asciiOnly = !option.Unicode
	model.styles = StylesFromTerminalPalette(theme.GetTerminalPalette(themeMode), colorEnabled)
	programOutput := &cursorStyleWriter{output: output}
	programOptions := []tea.ProgramOption{tea.WithInput(input), tea.WithOutput(programOutput)}
	if option.Mouse {
		programOptions = append(programOptions, tea.WithMouseCellMotion())
	}
	programOptions = append(programOptions, tea.WithAltScreen())
	program := tea.NewProgram(model, programOptions...)
	_, err := program.Run()
	return err
}

func (model Model) Init() tea.Cmd {
	return nil
}

func (model Model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		model.width = message.Width
		model.height = message.Height
		size := terminal.ForDimensions(message.Width, message.Height)
		model.sizeMode = size.Mode
		model.layout = GetLayoutConfig(size.Mode)
	case lookupFinishedMsg:
		model.input = ""
		if message.err != nil {
			model.result = ""
			model.message = model.styles.Error.Render(i18n.T(model.language, "common.error", nil) + ": " + message.err.Error())
		} else {
			model.result = strings.TrimSpace(message.result)
			model.message = model.styles.Success.Render(i18n.T(model.language, "common.success", nil))
		}
	case apiRequestFinishedMsg:
		model.apiLoading = false
		model.apiResponse = sanitizeConsoleText(message.response, model.language)
		if message.err != nil {
			model.apiError = sanitizeConsoleText(message.err.Error(), model.language)
		} else {
			model.apiError = ""
		}
	case tea.KeyMsg:
		if model.screen == screenMenu {
			return model.updateMenu(message)
		}
		if model.screen == screenAPI {
			return model.updateAPI(message)
		}
		if model.screen == screenCommand {
			return model.updateCommand(message)
		}
		if model.screen == screenHelp {
			return model.updateHelp(message)
		}
		return model.updateLookup(message)
	}
	return model, nil
}

func (model Model) updateLookup(message tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch message.String() {
	case "ctrl+c":
		return model, tea.Quit
	case "esc":
		model.screen = screenMenu
		model.message = ""
		return model, nil
	case "q":
		if model.input == "" {
			return model, tea.Quit
		}
		model.input += "q"
		model.message = ""
	case "backspace", "ctrl+h":
		if len(model.input) > 0 {
			model.input = model.input[:len(model.input)-1]
		}
		model.message = ""
	case "enter":
		if len(model.input) != 5 || !allASCIIDigits(model.input) {
			model.message = model.styles.Error.Render(i18n.T(model.language, "zipcodes.invalid_zip", nil))
			return model, nil
		}
		code := model.input
		return model, func() tea.Msg {
			result, err := model.lookup(code)
			return lookupFinishedMsg{result: result, err: err}
		}
	default:
		if len(message.Runes) == 1 && message.Runes[0] >= ' ' && message.Runes[0] <= '~' {
			model.screen = screenLookup
			model.input += string(message.Runes[0])
			model.message = ""
		}
	}
	return model, nil
}

func (model Model) updateMenu(message tea.KeyMsg) (tea.Model, tea.Cmd) {
	if model.searchActive {
		switch message.String() {
		case "esc":
			model.searchActive = false
			model.searchQuery = ""
			model.menuIndex = 0
			return model, nil
		case "enter":
			model.searchActive = false
			return model, nil
		case "tab", "shift+tab":
			model.searchActive = false
			if message.String() == "tab" {
				model.moveMenuSelection(1)
			} else {
				model.moveMenuSelection(-1)
			}
			return model, nil
		case "backspace", "ctrl+h":
			runes := []rune(model.searchQuery)
			if len(runes) > 0 {
				model.searchQuery = string(runes[:len(runes)-1])
			}
			model.menuIndex = firstMenuItem(model.visibleMenuItems())
			return model, nil
		default:
			if len(message.Runes) == 1 && unicode.IsPrint(message.Runes[0]) {
				model.searchQuery += string(message.Runes[0])
				model.menuIndex = firstMenuItem(model.visibleMenuItems())
			}
			return model, nil
		}
	}
	switch message.String() {
	case "ctrl+c", "q":
		return model, tea.Quit
	case "esc":
		if model.searchQuery != "" {
			model.searchQuery = ""
			model.menuIndex = 0
			return model, nil
		}
		return model, tea.Quit
	case "?", "h":
		model.screen = screenHelp
	case "/":
		model.searchActive = true
		model.searchQuery = ""
		model.menuIndex = 0
	case "up", "k":
		model.moveMenuSelection(-1)
	case "down", "j":
		model.moveMenuSelection(1)
	case "tab":
		model.moveMenuSelection(1)
	case "shift+tab":
		model.moveMenuSelection(-1)
	case "g":
		items := model.visibleMenuItems()
		if len(items) > 0 {
			model.menuIndex = items[0]
		}
	case "G":
		items := model.visibleMenuItems()
		if len(items) > 0 {
			model.menuIndex = items[len(items)-1]
		}
	case "enter", "space", " ":
		model.openMenuItem(model.menuIndex)
	default:
		if len(message.Runes) == 1 && message.Runes[0] >= '0' && message.Runes[0] <= '9' {
			index := 0
			if message.Runes[0] == '0' {
				index = len(commandNames)
			} else {
				index = int(message.Runes[0] - '1')
			}
			model.openMenuItem(index)
		}
	}
	return model, nil
}

func (model Model) updateHelp(message tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch message.String() {
	case "ctrl+c", "q":
		return model, tea.Quit
	case "esc", "enter", "?", "h":
		model.screen = screenMenu
	}
	return model, nil
}

func firstMenuItem(items []int) int {
	if len(items) == 0 {
		return -1
	}
	return items[0]
}

func (model *Model) moveMenuSelection(direction int) {
	items := model.visibleMenuItems()
	if len(items) == 0 {
		model.menuIndex = -1
		return
	}
	position := 0
	for index, item := range items {
		if item == model.menuIndex {
			position = index
			break
		}
	}
	position = (position + direction + len(items)) % len(items)
	model.menuIndex = items[position]
}

func (model *Model) openMenuItem(index int) {
	if index < 0 || index > len(commandNames) {
		return
	}
	if index == len(commandNames) {
		model.screen = screenAPI
		model.apiError = ""
		return
	}
	if index == 0 {
		model.screen = screenLookup
		model.message = ""
		return
	}
	model.commandIndex = index
	model.screen = screenCommand
}

var commandNames = []string{"lookup", "search", "nearby", "city", "state", "autocomplete", "stats", "random", "dataset"}

func (model Model) updateCommand(message tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch message.String() {
	case "ctrl+c":
		return model, tea.Quit
	case "esc":
		model.screen = screenMenu
		model.commandInput = ""
		model.message = ""
		return model, nil
	case "backspace", "ctrl+h":
		model.commandInput = removeLastRune(model.commandInput)
	case "ctrl+u":
		model.commandInput = ""
	case "enter":
		command := commandNames[model.commandIndex]
		if command != "stats" && command != "random" && command != "dataset" && strings.TrimSpace(model.commandInput) == "" {
			model.message = model.styles.Error.Render(i18n.T(model.language, "client.command.input_required", nil))
			return model, nil
		}
		if model.commandRequest == nil {
			model.message = model.styles.Error.Render(i18n.T(model.language, "client.command.handler_missing", nil))
			return model, nil
		}
		command, input := command, strings.TrimSpace(model.commandInput)
		model.apiLoading = true
		model.apiResponse = ""
		model.apiError = ""
		return model, func() tea.Msg {
			response, err := model.commandRequest(command, input)
			return apiRequestFinishedMsg{response: response, err: err}
		}
	default:
		if len(message.Runes) == 1 && unicode.IsPrint(message.Runes[0]) {
			model.commandInput += string(message.Runes[0])
			model.message = ""
		}
	}
	return model, nil
}

func (model Model) updateAPI(message tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch message.String() {
	case "ctrl+c":
		return model, tea.Quit
	case "esc":
		model.screen = screenMenu
		model.apiError = ""
		return model, nil
	case "tab", "shift+tab":
		if message.String() == "tab" {
			model.apiFocus = (model.apiFocus + 1) % 3
		} else {
			model.apiFocus = (model.apiFocus + 2) % 3
		}
		return model, nil
	case "up", "down":
		if model.apiFocus == 0 {
			methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
			index := 0
			for i, method := range methods {
				if model.apiMethod == method {
					index = i
					break
				}
			}
			if message.String() == "up" {
				index = (index + len(methods) - 1) % len(methods)
			} else {
				index = (index + 1) % len(methods)
			}
			model.apiMethod = methods[index]
			model.apiError = ""
			return model, nil
		}
	case "backspace", "ctrl+h":
		model.editAPIField(func(value string) string {
			return removeLastRune(value)
		})
		model.apiError = ""
		return model, nil
	case "ctrl+u":
		model.editAPIField(func(string) string { return "" })
		model.apiError = ""
		return model, nil
	case "ctrl+enter":
		return model.submitAPIRequest()
	case "enter":
		if model.apiFocus < 2 {
			model.apiFocus++
			return model, nil
		}
		return model.submitAPIRequest()
	default:
		if len(message.Runes) == 1 && unicode.IsPrint(message.Runes[0]) && (model.apiFocus != 0 || message.Runes[0] <= '~') {
			if model.apiFocus == 0 {
				model.apiMethod = strings.ToUpper(string(message.Runes[0]))
			} else {
				model.editAPIField(func(value string) string { return value + string(message.Runes[0]) })
			}
			model.apiError = ""
		}
	}
	return model, nil
}

func removeLastRune(value string) string {
	runes := []rune(value)
	if len(runes) == 0 {
		return value
	}
	return string(runes[:len(runes)-1])
}

func (model *Model) editAPIField(update func(string) string) {
	switch model.apiFocus {
	case 1:
		model.apiPath = update(model.apiPath)
	case 2:
		model.apiBody = update(model.apiBody)
	}
}

func (model Model) submitAPIRequest() (tea.Model, tea.Cmd) {
	if err := validateAPIConsoleRequest(model.apiMethod, model.apiPath, model.apiBody, model.language); err != nil {
		model.apiError = err.Error()
		return model, nil
	}
	if model.apiRequest == nil {
		model.apiError = i18n.T(model.language, "client.api.handler_missing", nil)
		return model, nil
	}
	model.apiLoading = true
	model.apiResponse = ""
	model.apiError = ""
	method, path, body := model.apiMethod, model.apiPath, model.apiBody
	return model, func() tea.Msg {
		response, err := model.apiRequest(method, path, body)
		return apiRequestFinishedMsg{response: response, err: err}
	}
}

func validateAPIConsoleRequest(method, path, body string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	switch strings.ToUpper(strings.TrimSpace(method)) {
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
			return errors.New(i18n.T(language, "client.api.dot_segments", nil))
		}
	}
	if strings.TrimSpace(body) != "" && !json.Valid([]byte(body)) {
		return errors.New(i18n.T(language, "client.api.invalid_body", nil))
	}
	return nil
}

func sanitizeConsoleText(value string, languages ...string) string {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	var clean strings.Builder
	for _, character := range value {
		if character == '\n' || character == '\r' || character == '\t' || !unicode.IsControl(character) {
			clean.WriteRune(character)
		}
		if clean.Len() >= 32*1024 {
			clean.WriteString("\n" + i18n.T(language, "client.api.truncated", nil))
			break
		}
	}
	return clean.String()
}

func (model Model) View() string {
	width := model.width
	if width <= 0 {
		width = 40
	}
	if width > 400 {
		width = 400
	}
	switch model.screen {
	case screenMenu:
		return model.viewMenu(width)
	case screenAPI:
		return model.viewAPI(width)
	case screenCommand:
		return model.viewCommand(width)
	case screenHelp:
		return model.viewHelp(width)
	}
	return model.viewLookup(width)
}

func (model Model) viewMenu(width int) string {
	items := model.visibleMenuItems()
	content := ""
	if model.layout.ShowHeader {
		content += model.styles.Title.Render(i18n.T(model.language, "client.menu.title", nil)) + "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.menu.choose", nil)) + "\n"
	}
	if model.searchActive {
		content += model.styles.Selected.Render(i18n.T(model.language, "client.menu.search_prompt", nil)+": "+model.searchQuery) + "\n"
	} else if model.searchQuery != "" {
		content += model.styles.Muted.Render(i18n.T(model.language, "client.menu.search_prompt", nil)+": "+model.searchQuery) + "\n"
	}
	rows := len(items)
	if model.height > 0 && rows > model.height-5 {
		rows = model.height - 5
	}
	if rows < 1 && len(items) > 0 {
		rows = 1
	}
	selectedPosition := 0
	for position, index := range items {
		if index == model.menuIndex {
			selectedPosition = position
			break
		}
	}
	start := 0
	if selectedPosition >= rows {
		start = selectedPosition - rows + 1
	}
	end := start + rows
	if end > len(items) {
		end = len(items)
	}
	for _, index := range items[start:end] {
		item := model.menuItemLabel(index)
		shortcut := string(rune('1' + index))
		if index == 9 {
			shortcut = "0"
		}
		entry := "  " + shortcut + "  " + item
		if model.menuIndex == index {
			entry = model.styles.Selected.Render(model.pointer() + entry[1:])
		}
		content += entry + "\n"
	}
	if len(items) == 0 {
		content += model.styles.Muted.Render(i18n.T(model.language, "client.menu.no_results", nil)) + "\n"
	}
	hintKey := "client.menu.hint"
	if model.sizeMode == terminal.SizeModeMicro {
		hintKey = "client.menu.hint_micro"
	} else if model.sizeMode <= terminal.SizeModeCompact {
		hintKey = "client.menu.hint_compact"
	}
	if !model.layout.ShowFooter && model.sizeMode != terminal.SizeModeMicro {
		hintKey = ""
	}
	if hintKey != "" {
		content += model.styles.Muted.Render(i18n.T(model.language, hintKey, nil))
	}
	return model.wrapView(model.withBannerHeader(content), width)
}

func (model Model) viewCommand(width int) string {
	command := commandNames[model.commandIndex]
	content := model.styles.Title.Render(i18n.T(model.language, "client.commands."+command, nil)) + "\n\n"
	if command == "stats" || command == "random" || command == "dataset" {
		content += i18n.T(model.language, "client.command.run_hint", nil) + "\n"
	} else {
		label := i18n.T(model.language, "client.command.input", nil)
		content += label + labelSeparator(model.language) + model.styles.Selected.Render(model.commandInput+" ") + "\n"
	}
	if model.apiLoading {
		content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.api.loading", nil)) + "\n"
	}
	if model.message != "" && model.apiError == "" && model.apiResponse == "" && !model.apiLoading {
		content += "\n" + model.message + "\n"
	}
	if model.apiError != "" {
		content += "\n" + model.styles.Error.Render(i18n.T(model.language, "common.error", nil)+labelSeparator(model.language)+model.apiError) + "\n"
	}
	if model.apiResponse != "" {
		content += "\n" + renderConsoleResponse(model.apiResponse, width-10, model.responseLineLimit(), model.language) + "\n"
	}
	content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.command.hint", nil))
	return model.wrapView(model.withBannerHeader(content), width)
}

func (model Model) viewLookup(width int) string {
	title := i18n.T(model.language, "zipcodes.title", nil)
	content := model.styles.Title.Render(title) + "\n" + model.styles.Muted.Render(i18n.T(model.language, "zipcodes.search_label", nil)) + "\n\n"
	label := i18n.T(model.language, "zipcodes.zip_code", nil)
	content += label + labelSeparator(model.language) + model.styles.Selected.Render(model.input+" ") + "\n"
	if model.message != "" {
		content += "\n" + model.message + "\n"
	}
	if model.result != "" {
		content += "\n" + model.result + "\n"
	}
	content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.lookup.hint", nil))
	return model.wrapView(model.withBannerHeader(content), width)
}

func (model Model) viewAPI(width int) string {
	method := i18n.T(model.language, "client.api.method", nil) + labelSeparator(model.language) + model.apiMethod
	path := i18n.T(model.language, "client.api.path", nil) + labelSeparator(model.language) + model.apiPath
	body := i18n.T(model.language, "client.api.body", nil) + labelSeparator(model.language) + model.apiBody
	if model.apiFocus == 0 {
		method = model.styles.Selected.Render(model.pointer() + " " + method)
	}
	if model.apiFocus == 1 {
		path = model.styles.Selected.Render(model.pointer() + " " + path)
	}
	if model.apiFocus == 2 {
		body = model.styles.Selected.Render(model.pointer() + " " + body)
	}
	content := model.styles.Title.Render(i18n.T(model.language, "client.menu.api", nil)) + "\n"
	content += model.styles.Muted.Render(i18n.T(model.language, "client.api.description", nil)) + "\n\n"
	content += method + "\n" + path + "\n" + body + "\n"
	if model.apiLoading {
		content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.api.loading", nil)) + "\n"
	}
	if model.apiError != "" {
		content += "\n" + model.styles.Error.Render(i18n.T(model.language, "common.error", nil)+labelSeparator(model.language)+model.apiError) + "\n"
	}
	if model.apiResponse != "" {
		content += "\n" + model.styles.Success.Render(i18n.T(model.language, "client.api.response", nil)) + "\n" + renderConsoleResponse(model.apiResponse, width-10, model.responseLineLimit(), model.language) + "\n"
	}
	content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.api.hint", nil))
	return model.wrapView(model.withBannerHeader(content), width)
}

func (model Model) viewHelp(width int) string {
	if model.sizeMode == terminal.SizeModeMicro {
		content := i18n.T(model.language, "client.menu.hint_micro", nil)
		return model.wrapView(content, width)
	}
	content := model.styles.Title.Render(i18n.T(model.language, "client.menu.help_title", nil)) + "\n"
	content += i18n.T(model.language, "client.menu.help_navigation", nil) + "\n"
	content += i18n.T(model.language, "client.menu.help_search", nil) + "\n"
	content += i18n.T(model.language, "client.menu.help_exit", nil) + "\n"
	content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.menu.help_hint", nil))
	return model.wrapView(model.withBannerHeader(content), width)
}

func (model Model) withBannerHeader(content string) string {
	if !model.layout.ShowHeader || model.bannerTitle == "" {
		return content
	}
	title, server := model.bannerTitle, model.bannerServer
	if model.bannerEmojis && model.width >= 60 {
		title, server = model.bannerFancyTitle, model.bannerFancyServer
	}
	return model.styles.Title.Render(title) + "\n" + model.styles.Muted.Render(server) + "\n\n" + content
}

func (model Model) wrapView(content string, width int) string {
	contentWidth := width
	if model.layout.ShowBorders {
		contentWidth -= 4
		if contentWidth < 1 {
			contentWidth = 1
		}
		return lipgloss.NewStyle().MaxWidth(contentWidth).Padding(1, 2).Border(lipgloss.RoundedBorder()).Render(content)
	}
	if model.sizeMode == terminal.SizeModeMicro {
		return lipgloss.NewStyle().MaxWidth(contentWidth).Render(content)
	}
	contentWidth -= 2
	if contentWidth < 1 {
		contentWidth = 1
	}
	return lipgloss.NewStyle().MaxWidth(contentWidth).Padding(0, 1).Render(content)
}

func (model Model) menuItemLabel(index int) string {
	if index == len(commandNames) {
		return i18n.T(model.language, "client.menu.api", nil)
	}
	return i18n.T(model.language, "client.commands."+commandNames[index], nil)
}

func (model Model) pointer() string {
	if model.asciiOnly {
		return ">"
	}
	return "›"
}

func labelSeparator(language string) string {
	if language == "fr" {
		return "\u202f: "
	}
	return ": "
}

func (model Model) visibleMenuItems() []int {
	items := make([]int, 0, len(commandNames)+1)
	query := strings.ToLower(strings.TrimSpace(model.searchQuery))
	for index := 0; index <= len(commandNames); index++ {
		if query == "" || strings.Contains(strings.ToLower(model.menuItemLabel(index)), query) || index < len(commandNames) && strings.Contains(commandNames[index], query) || index == len(commandNames) && strings.Contains("api", query) {
			items = append(items, index)
		}
	}
	return items
}

func (model Model) responseLineLimit() int {
	if model.height <= 0 {
		return 8
	}
	lines := model.height - 16
	if lines < 1 {
		return 1
	}
	if lines > 8 {
		return 8
	}
	return lines
}

func renderConsoleResponse(value string, width, maxLines int, languages ...string) string {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if width < 16 {
		width = 16
	}
	lines := strings.Split(value, "\n")
	visible := min(len(lines), maxLines)
	var rendered strings.Builder
	for index := 0; index < visible; index++ {
		line := []rune(lines[index])
		if len(line) > width {
			line = append(line[:width-1], '…')
		}
		rendered.WriteString(string(line))
		if index+1 < visible {
			rendered.WriteByte('\n')
		}
	}
	if len(lines) > visible {
		rendered.WriteString("\n" + i18n.T(language, "client.api.hidden", nil))
	}
	return rendered.String()
}

func allASCIIDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
