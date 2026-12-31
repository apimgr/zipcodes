package tui

import (
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/theme"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var ErrSetupCancelled = errors.New("server setup cancelled")

type SetupResult struct {
	Server       string
	Token        string
	SaveConfig   bool
	SetAsDefault bool
}

type SetupCheck func(server, token string) error

type SetupModel struct {
	server       string
	token        string
	focus        int
	message      string
	check        SetupCheck
	language     string
	styles       TUIStyles
	saveConfig   bool
	setAsDefault bool
	result       SetupResult
	cancel       bool
}

type setupFinishedMsg struct {
	result SetupResult
	err    error
}

func NewSetupModel(themeMode string, check SetupCheck, languages ...string) SetupModel {
	language := "en"
	if len(languages) > 0 && i18n.IsSupported(languages[0]) {
		language = languages[0]
	}
	return SetupModel{check: check, language: language, styles: StylesFromTerminalPalette(theme.GetTerminalPalette(themeMode)), saveConfig: true}
}

func RunSetup(input io.Reader, output io.Writer, themeMode string, check SetupCheck, languages ...string) (SetupResult, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	return RunSetupWithOptions(input, output, themeMode, check, language)
}

func RunSetupWithOptions(input io.Reader, output io.Writer, themeMode string, check SetupCheck, language string) (SetupResult, error) {
	if check == nil {
		return SetupResult{}, errors.New(i18n.T(language, "client.messages.system_error", nil))
	}
	model := NewSetupModel(themeMode, check, language)
	options := []tea.ProgramOption{tea.WithInput(input), tea.WithOutput(&cursorStyleWriter{output: output}), tea.WithAltScreen()}
	program := tea.NewProgram(model, options...)
	finalModel, err := program.Run()
	if err != nil {
		return SetupResult{}, err
	}
	model, ok := finalModel.(SetupModel)
	if !ok {
		return SetupResult{}, errors.New(i18n.T(language, "client.messages.system_error", nil))
	}
	if model.cancel {
		return SetupResult{}, ErrSetupCancelled
	}
	return model.result, nil
}

func (model SetupModel) Init() tea.Cmd {
	return nil
}

func (model SetupModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case setupFinishedMsg:
		if message.err != nil {
			model.message = model.styles.Error.Render(i18n.T(model.language, "common.error", nil) + ": " + message.err.Error())
			return model, nil
		}
		model.result = message.result
		return model, tea.Quit
	case tea.KeyMsg:
		switch message.String() {
		case "ctrl+c", "esc":
			model.cancel = true
			return model, tea.Quit
		case "tab", "shift+tab":
			if message.String() == "tab" {
				model.focus = (model.focus + 1) % 4
			} else {
				model.focus = (model.focus + 3) % 4
			}
		case "space", " ":
			switch model.focus {
			case 2:
				model.saveConfig = !model.saveConfig
				model.message = ""
			case 3:
				model.setAsDefault = !model.setAsDefault
				model.message = ""
			}
		case "backspace", "ctrl+h":
			if model.focus == 0 && len(model.server) > 0 {
				model.server = model.server[:len(model.server)-1]
			}
			if model.focus == 1 && len(model.token) > 0 {
				model.token = model.token[:len(model.token)-1]
			}
		case "enter":
			if model.focus == 2 {
				model.saveConfig = !model.saveConfig
				model.message = ""
				return model, nil
			}
			if model.focus == 3 {
				model.setAsDefault = !model.setAsDefault
				model.message = ""
				return model, nil
			}
			if !validSetupServerURL(model.server) {
				model.message = model.styles.Error.Render(i18n.T(model.language, "client.setup.invalid_server", nil))
				return model, nil
			}
			server, token, saveConfig, setAsDefault := model.server, model.token, model.saveConfig, model.setAsDefault
			model.message = model.styles.Muted.Render(i18n.T(model.language, "client.api.loading", nil))
			return model, func() tea.Msg {
				return setupFinishedMsg{result: SetupResult{Server: server, Token: token, SaveConfig: saveConfig, SetAsDefault: setAsDefault}, err: model.check(server, token)}
			}
		default:
			if len(message.Runes) == 1 && message.Runes[0] >= ' ' && message.Runes[0] <= '~' {
				switch model.focus {
				case 0:
					model.server += string(message.Runes[0])
				case 1:
					model.token += string(message.Runes[0])
				default:
					return model, nil
				}
				model.message = ""
			}
		}
	}
	return model, nil
}

func (model SetupModel) View() string {
	serverStyle := lipgloss.NewStyle()
	tokenStyle := lipgloss.NewStyle()
	saveStyle := model.styles.Muted
	defaultStyle := model.styles.Muted
	switch model.focus {
	case 0:
		serverStyle = model.styles.Selected
	case 1:
		tokenStyle = model.styles.Selected
	case 2:
		saveStyle = model.styles.Selected
	case 3:
		defaultStyle = model.styles.Selected
	}
	serverLabel := i18n.T(model.language, "client.setup.server", nil)
	tokenLabel := i18n.T(model.language, "client.setup.token", nil)
	content := model.styles.Title.Render(i18n.T(model.language, "client.setup.title", nil)) + "\n\n"
	content += serverLabel + "\n" + serverStyle.Render(model.server+" ") + "\n\n"
	content += tokenLabel + "\n" + tokenStyle.Render(strings.Repeat("•", len(model.token))+" ") + "\n"
	check := "[ ]"
	if model.saveConfig {
		check = "[x]"
	}
	saveLabel := check + " " + i18n.T(model.language, "client.setup.save", nil)
	content += saveStyle.Render(saveLabel) + "\n"
	defaultCheck := "[ ]"
	if model.setAsDefault {
		defaultCheck = "[x]"
	}
	defaultLabel := defaultCheck + " " + i18n.T(model.language, "client.setup.set_default", nil)
	content += defaultStyle.Render(defaultLabel) + "\n"
	if model.message != "" {
		content += "\n" + model.message + "\n"
	}
	content += "\n" + model.styles.Muted.Render(i18n.T(model.language, "client.setup.hint", nil))
	return lipgloss.NewStyle().Width(72).Padding(1, 2).Border(lipgloss.RoundedBorder()).Render(content)
}

func validSetupServerURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil
}
