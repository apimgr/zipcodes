package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	clientcommand "github.com/apimgr/zipcodes/src/client/command"
	clientgui "github.com/apimgr/zipcodes/src/client/gui"
	clienttui "github.com/apimgr/zipcodes/src/client/tui"
	"github.com/apimgr/zipcodes/src/common/display"
	"github.com/apimgr/zipcodes/src/common/i18n"
	outpututil "github.com/apimgr/zipcodes/src/common/output"
	"github.com/apimgr/zipcodes/src/common/specversion"
	themepkg "github.com/apimgr/zipcodes/src/common/theme"
	"github.com/apimgr/zipcodes/src/config"
	shellcmd "github.com/apimgr/zipcodes/src/shell"
	updatepkg "github.com/apimgr/zipcodes/src/update"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

var (
	zipPattern = regexp.MustCompile(`^[0-9]{5}$`)
)

const (
	projectName        = "zipcodes"
	internalOrg        = "apimgr"
	defaultSearchLimit = 20
)

type cliConfig struct {
	App struct {
		SpecVersion string `yaml:"spec_version"`
	} `yaml:"app"`
	Server struct {
		Primary    string `yaml:"primary"`
		APIVersion string `yaml:"api_version"`
		Timeout    string `yaml:"timeout"`
		Retry      int    `yaml:"retry"`
		RetryDelay string `yaml:"retry_delay"`
	} `yaml:"server"`
	Auth struct {
		Token     string `yaml:"token"`
		TokenFile string `yaml:"token_file"`
	} `yaml:"auth"`
	Display struct {
		Mode string `yaml:"mode"`
	} `yaml:"display"`
	Output struct {
		Format  string `yaml:"format"`
		Color   string `yaml:"color"`
		Emoji   *bool  `yaml:"emoji,omitempty"`
		Pager   string `yaml:"pager"`
		Quiet   bool   `yaml:"quiet"`
		Verbose bool   `yaml:"verbose"`
	} `yaml:"output"`
	TUI struct {
		Enabled bool   `yaml:"enabled"`
		Theme   string `yaml:"theme"`
		Mouse   bool   `yaml:"mouse"`
		Unicode bool   `yaml:"unicode"`
	} `yaml:"tui"`
	Logging struct {
		Level  string          `yaml:"level"`
		File   string          `yaml:"file"`
		Rotate string          `yaml:"rotate"`
		Keep   string          `yaml:"keep"`
		Events map[string]bool `yaml:"events"`
	} `yaml:"log"`
	Cache struct {
		Enabled bool   `yaml:"enabled"`
		TTL     string `yaml:"ttl"`
		MaxSize string `yaml:"max_size"`
	} `yaml:"cache"`
	Debug    bool           `yaml:"debug"`
	Defaults map[string]any `yaml:"defaults"`
	Update   struct {
		Auto bool `yaml:"auto"`
	} `yaml:"update"`
}

type truthyFlag struct {
	value bool
}

func (flag *truthyFlag) String() string {
	return fmt.Sprint(flag.value)
}

func (flag *truthyFlag) Set(value string) error {
	parsed, err := config.ParseBool(value, flag.value)
	if err != nil {
		return err
	}
	flag.value = parsed
	return nil
}

func (*truthyFlag) IsBoolFlag() bool { return true }

func parseTruthy(value string) (bool, bool) {
	parsed, err := config.ParseBool(value, false)
	return parsed, err == nil
}

type lookupResponse struct {
	Success bool `json:"ok"`
	Data    struct {
		Zip       string   `json:"zip"`
		ZipCode   int      `json:"zip_code"`
		City      string   `json:"city"`
		State     string   `json:"state"`
		StateFull string   `json:"state_full"`
		County    string   `json:"county"`
		Latitude  any      `json:"latitude"`
		Longitude any      `json:"longitude"`
		Timezone  string   `json:"timezone"`
		AreaCodes []string `json:"area_codes"`
	} `json:"data"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

type discoveryResponse struct {
	OK   bool `json:"ok"`
	Data struct {
		Name string `json:"name"`
		API  struct {
			CurrentVersion string `json:"current_version"`
		} `json:"api"`
		CLIMinVersion string                    `json:"cli_min_version"`
		CLIVersions   map[string]cliVersionInfo `json:"cli_versions"`
	} `json:"data"`
}

type cliVersionInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func main() {
	if handled, err := updatepkg.RunWindowsReplacementHelper(); handled {
		if err != nil {
			_ = writeWindowsHelperError(os.Stderr, resolveCLIHelpLanguage(os.Args[1:]), filepath.Base(os.Args[0]), err)
			os.Exit(1)
		}
		return
	}
	if handled, code := shellcmd.Handle(os.Args[1:], filepath.Base(os.Args[0]), resolveCLIHelpLanguage(os.Args[1:]), os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return
	}
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		code := cliExitCode(err)
		_ = writeCLIError(os.Stderr, resolveCLIHelpLanguage(os.Args[1:]), filepath.Base(os.Args[0]), err)
		os.Exit(code)
	}
}

func writeCLIError(output io.Writer, language, binary string, err error) error {
	message := err.Error()
	switch {
	case errors.Is(err, errInvalidClientArguments):
		message = i18n.T(language, "client.messages.invalid_arguments", nil)
	case errors.Is(err, errInvalidAPIToken):
		message = i18n.T(language, "client.messages.invalid_api_token", nil)
	case errors.Is(err, errEmptyTokenFile):
		message = i18n.T(language, "client.messages.empty_token_file", nil)
	}
	if _, writeErr := fmt.Fprintf(output, "%s: %s\n", i18n.T(language, "common.error", nil), message); writeErr != nil {
		return writeErr
	}
	if cliExitCode(err) == 2 {
		_, err = fmt.Fprintln(output, i18n.T(language, "client.messages.run_help", map[string]any{"binary": binary}))
		return err
	}
	return nil
}

func writeWindowsHelperError(output io.Writer, language, binary string, cause error) error {
	return writeCLIError(output, language, binary, cliRestartFailure(language, cause))
}

func run(args []string, stdout, stderr io.Writer) error {
	return runWithDisplayEnvInput(args, os.Stdin, stdout, stderr, display.DetectDisplayEnv())
}

func runWithDisplayEnvInput(args []string, input io.Reader, stdout, stderr io.Writer, environment display.DisplayEnv) (runErr error) {
	var trace *requestTrace
	name := filepath.Base(os.Args[0])
	reportedVersion := displayVersion(Version, CommitID)
	helpLanguage := resolveCLIHelpLanguage(args)
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	normalizedArgs := normalizeBooleanFlagArgs(args, "--"+clientcommand.FlagDebug)
	helpRequested := false
	valueFlags := map[string]struct{}{
		clientcommand.FlagServer: {}, clientcommand.FlagToken: {}, clientcommand.FlagTokenFile: {},
		clientcommand.FlagConfig: {}, clientcommand.FlagFormat: {}, clientcommand.FlagColor: {},
		clientcommand.FlagLanguage: {}, clientcommand.FlagUpdate: {},
	}
	for index := 0; index < len(normalizedArgs); index++ {
		argument := normalizedArgs[index]
		if argument == "--" {
			break
		}
		if !strings.HasPrefix(argument, "-") || argument == "-" {
			break
		}
		nameValue := strings.TrimLeft(argument, "-")
		if strings.Contains(nameValue, "=") {
			nameValue = strings.SplitN(nameValue, "=", 2)[0]
		}
		if nameValue == "help" || nameValue == "h" {
			helpRequested = true
			break
		}
		if _, consumesNext := valueFlags[nameValue]; consumesNext && !strings.Contains(argument, "=") {
			index++
			continue
		}
		if nameValue != "debug" && nameValue != "version" && nameValue != "v" {
			break
		}
	}
	searchTerminator := hasLeadingOptionTerminator(normalizedArgs, valueFlags)
	serverHelp := i18n.T(helpLanguage, "client.help.server", nil)
	if isValidServerURL(OfficialSite) {
		serverHelp = i18n.T(helpLanguage, "client.help.server_default", map[string]any{"url": OfficialSite})
	}
	serverFlag := flags.String(clientcommand.FlagServer, "", serverHelp)
	tokenFlag := flags.String(clientcommand.FlagToken, "", i18n.T(helpLanguage, "client.help.token", nil))
	tokenFileFlag := flags.String(clientcommand.FlagTokenFile, "", i18n.T(helpLanguage, "client.help.token_file", nil))
	configFlag := flags.String(clientcommand.FlagConfig, "", i18n.T(helpLanguage, "client.help.config", nil))
	formatFlag := flags.String(clientcommand.FlagFormat, "", i18n.T(helpLanguage, "client.help.format", nil))
	var searchLimit int
	searchLimitProvided := false
	flags.Func(clientcommand.FlagLimit, i18n.T(helpLanguage, "client.help.limit", nil), func(value string) error {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		searchLimit = parsed
		searchLimitProvided = true
		return nil
	})
	colorFlag := flags.String(clientcommand.FlagColor, "", i18n.T(helpLanguage, "client.help.color", nil))
	languageFlag := flags.String(clientcommand.FlagLanguage, "", i18n.T(helpLanguage, "client.help.language", nil))
	updateFlag := flags.String(clientcommand.FlagUpdate, "", i18n.T(helpLanguage, "client.help.update", nil))
	var debugFlag truthyFlag
	flags.Var(&debugFlag, clientcommand.FlagDebug, i18n.T(helpLanguage, "client.help.debug", nil))
	showVersion := flags.Bool(clientcommand.FlagVersion, false, i18n.T(helpLanguage, "client.help.version", nil))
	flags.BoolVar(showVersion, "v", false, i18n.T(helpLanguage, "client.help.version", nil))
	flags.Usage = func() {
		usageOutput := stderr
		if helpRequested {
			usageOutput = stdout
		}
		flags.SetOutput(usageOutput)
		values := map[string]any{"binary": name}
		_, _ = fmt.Fprintln(usageOutput, i18n.T(helpLanguage, "client.help.usage", values))
		_, _ = fmt.Fprintln(usageOutput, i18n.T(helpLanguage, "client.help.api_usage", values))
		_, _ = fmt.Fprintln(usageOutput, i18n.T(helpLanguage, "client.help.interactive", values))
		_, _ = fmt.Fprintln(usageOutput, i18n.T(helpLanguage, "client.help.summary", nil))
		_, _ = fmt.Fprintf(usageOutput, "  -h, --help              %s\n", i18n.T(helpLanguage, "client.help.help", nil))
		_, _ = fmt.Fprintln(usageOutput, shellcmd.HelpText(name, helpLanguage))
		_, _ = fmt.Fprintln(usageOutput, i18n.T(helpLanguage, "client.help.commands_title", nil))
		for _, command := range clientcommand.Definitions() {
			_, _ = fmt.Fprintf(usageOutput, "  %-24s %s\n", command.Usage, i18n.T(helpLanguage, "client.help."+command.HelpKey, nil))
		}
		_, _ = fmt.Fprintf(usageOutput, "  %s METHOD /api/PATH [JSON_BODY]  %s\n", clientcommand.APICommand, i18n.T(helpLanguage, "client.help.command_api", nil))
		flags.PrintDefaults()
	}
	if err := flags.Parse(normalizedArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return withCLIExitCode(2, clientFlagParseError{
			message: i18n.T(helpLanguage, "client.messages.invalid_arguments", nil),
			cause:   err,
		})
	}
	versionLanguage := resolveClientLanguage(*languageFlag, "")
	if *showVersion {
		built := BuildDate
		if built == "N/A" {
			built = i18n.T(versionLanguage, "client.messages.version_build_unavailable", nil)
		}
		_, err := fmt.Fprintf(stdout, "%s %s (%s)\n%s: %s\n%s: %s\n%s: %s/%s\n",
			name, reportedVersion, CommitID,
			i18n.T(versionLanguage, "client.messages.version_built", nil), built,
			i18n.T(versionLanguage, "client.messages.version_go", nil), runtime.Version(),
			i18n.T(versionLanguage, "client.messages.version_os_arch", nil), runtime.GOOS, runtime.GOARCH)
		return withCLIExitCode(74, localizedOutputFailure(versionLanguage, err))
	}
	earlyLanguage := resolveClientLanguage(*languageFlag, "")
	updateAction := strings.ToLower(strings.TrimSpace(*updateFlag))
	if updateAction != "" && updateAction != "check" && updateAction != "yes" {
		return withCLIExitCode(2, errors.New(i18n.T(earlyLanguage, "client.messages.invalid_update_option", nil)))
	}
	if updateAction != "" && flags.NArg() != 0 {
		return withCLIExitCode(2, errors.New(i18n.T(earlyLanguage, "client.messages.update_with_command", nil)))
	}
	commandProvided := flags.NArg() > 0 || updateAction != ""
	apiCommand := flags.NArg() > 0 && strings.EqualFold(flags.Arg(0), clientcommand.APICommand)
	explicitLookupCommand := flags.NArg() > 0 && strings.EqualFold(flags.Arg(0), "lookup")
	projectCommand := flags.NArg() > 0 && isZIPCommand(flags.Arg(0)) && !explicitLookupCommand
	bareSearchCommand := flags.NArg() > 0 && (searchTerminator || !apiCommand && !projectCommand && !explicitLookupCommand)
	searchCommand := bareSearchCommand || flags.NArg() > 0 && strings.EqualFold(flags.Arg(0), "search")
	if searchLimitProvided && (!searchCommand || searchLimit < 1 || searchLimit > 250) {
		return withCLIExitCode(2, errors.New(i18n.T(earlyLanguage, "client.messages.invalid_search_limit", nil)))
	}
	projectCommand = projectCommand || bareSearchCommand
	if apiCommand && (flags.NArg() < 3 || flags.NArg() > 4) {
		flags.Usage()
		return withCLIExitCode(2, errors.New(i18n.T(earlyLanguage, "client.messages.api_usage", nil)))
	}
	if err := prepareClientSpecVersion(); err != nil {
		return withCLIExitCode(78, localizedClientFailure(earlyLanguage, "directories_init_failed", err))
	}
	if err := ensureClientDirectories(); err != nil {
		return withCLIExitCode(78, localizedClientFailure(earlyLanguage, "directories_init_failed", err))
	}

	cfg, configPath, err := loadConfigFor(*configFlag, earlyLanguage)
	if err != nil {
		return withCLIExitCode(78, localizedClientFailure(earlyLanguage, "config_load_failed", err))
	}
	effectiveSearchLimit := defaultSearchLimit
	if searchCommand {
		effectiveSearchLimit, err = configuredSearchLimit(cfg.Defaults["limit"])
		if err != nil {
			return withCLIExitCode(78, errors.New(i18n.T(earlyLanguage, "client.messages.invalid_search_limit_config", nil)))
		}
		if searchLimitProvided {
			effectiveSearchLimit = searchLimit
		}
	}
	if _, statErr := os.Stat(configPath); errors.Is(statErr, os.ErrNotExist) {
		if strings.TrimSpace(*configFlag) != "" && filepath.Ext(strings.TrimSpace(*configFlag)) != "" {
			return withCLIExitCode(78, errors.New(i18n.T(earlyLanguage, "client.messages.config_path_missing", map[string]any{"path": configPath})))
		}
		if err := saveConfig(cfg, configPath); err != nil {
			return withCLIExitCode(78, localizedClientFailure(earlyLanguage, "config_create_failed", err))
		}
	} else if statErr != nil {
		return withCLIExitCode(78, localizedClientFailure(earlyLanguage, "config_inspect_failed", statErr))
	}
	if err := applyClientEnvironment(cfg, *languageFlag); err != nil {
		return withCLIExitCode(78, fmt.Errorf("%s: %w", i18n.T(earlyLanguage, "client.messages.invalid_environment_setting", nil), err))
	}
	language := resolveClientLanguage(*languageFlag, configuredClientLanguage(cfg))
	logger, previousLogOutput, err := configureClientLogging(cfg, language)
	if err != nil {
		return withCLIExitCode(78, localizedClientFailure(language, "logging_init_failed", err))
	}
	defer func() {
		logClientInvocation(language, runErr, trace)
		if closeErr := logger.Close(); closeErr != nil && runErr == nil {
			runErr = localizedClientFailure(language, "logging_close_failed", closeErr)
		}
		setActiveClientLogger(nil, "")
		log.SetOutput(previousLogOutput)
	}()
	if err := recordPendingUpdateEvent(stderr, language); err != nil {
		return withCLIExitCode(74, err)
	}
	debugEnabled := cfg.Debug
	if envDebug := strings.TrimSpace(os.Getenv("ZIPCODES_DEBUG")); envDebug != "" {
		debugEnabled = config.ParseBoolOrDefault("ZIPCODES_DEBUG", envDebug, cfg.Debug)
	}
	debugWasSet := false
	flags.Visit(func(item *flag.Flag) {
		if item.Name == "debug" {
			debugWasSet = true
		}
	})
	if debugWasSet {
		debugEnabled = debugFlag.value
	}
	colorMode := resolveColorMode(*colorFlag, os.Getenv("ZIPCODES_OUTPUT_COLOR"), cfg.Output.Color)
	if supplied := strings.TrimSpace(*colorFlag); supplied != "" && !validColorMode(supplied) {
		if !cfg.Output.Quiet {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "client.messages.invalid_color", nil))
		}
	}
	var colorEnabled bool
	var colorErr error
	if flagColor := strings.TrimSpace(*colorFlag); flagColor != "" && !strings.EqualFold(flagColor, "auto") {
		if forceColor, err := config.ParseBool(flagColor, false); err == nil {
			colorEnabled = outpututil.ColorEnabledFor(&forceColor, stdout, os.Getenv("NO_COLOR"), os.Getenv("TERM"))
		} else {
			colorEnabled, colorErr = resolveColorEnabled(colorMode, stdout, language)
		}
	} else {
		colorEnabled, colorErr = resolveColorEnabled(colorMode, stdout, language)
	}
	if colorErr != nil {
		if !cfg.Output.Quiet {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "client.messages.color_detection_failed", map[string]any{
				"error": i18n.T(language, "client.messages.system_error", nil),
			}))
		}
		colorEnabled, _ = resolveColorEnabled("auto", stdout, language)
	}
	displayMode, err := selectClientDisplayMode(cfg.Display.Mode, environment, commandProvided, clientgui.IsGUIAvailable(), language)
	if err != nil {
		configuredMode := strings.ToLower(strings.TrimSpace(cfg.Display.Mode))
		if configuredMode != "" && configuredMode != "auto" {
			return withCLIExitCode(2, err)
		}
	}
	if !cfg.TUI.Enabled && displayMode == display.DisplayModeTUI {
		displayMode = display.DisplayModeHeadless
	}
	serverFlagProvided, tokenFlagProvided := false, false
	flags.Visit(func(flag *flag.Flag) {
		switch flag.Name {
		case clientcommand.FlagServer:
			serverFlagProvided = true
		case clientcommand.FlagToken:
			tokenFlagProvided = true
		}
	})
	server := ""
	setupToken := ""
	serverFlagSelected := false
	serverCandidates := []serverAddressCandidate{}
	addCandidate := func(value, source string, explicit, persist bool) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil
		}
		candidate := serverAddressCandidate{URL: value, Source: source, Explicit: explicit, Persist: persist}
		if !isValidServerURL(value) {
			if explicit {
				return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.server_source_invalid", map[string]any{"source": source})))
			}
			if !cfg.Output.Quiet {
				_, _ = fmt.Fprintln(stderr, i18n.T(language, "client.messages.invalid_server_source", map[string]any{"source": source}))
			}
			return nil
		}
		serverCandidates = append(serverCandidates, candidate)
		return nil
	}
	if serverFlagProvided {
		if strings.TrimSpace(*serverFlag) == "" {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.server_source_invalid", map[string]any{"source": "--" + clientcommand.FlagServer})))
		}
		if err := addCandidate(*serverFlag, "--"+clientcommand.FlagServer, true, true); err != nil {
			return err
		}
	}
	if value := strings.TrimSpace(os.Getenv("ZIPCODES_SERVER_PRIMARY")); value != "" {
		if err := addCandidate(value, "ZIPCODES_SERVER_PRIMARY", true, false); err != nil {
			return err
		}
	}
	if value := strings.TrimSpace(os.Getenv("DOMAIN")); value != "" {
		domainURL, domainErr := domainServerURL(value, os.Getenv("PORT"))
		if domainErr != nil {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.server_source_invalid", map[string]any{"source": "DOMAIN"})))
		}
		if err := addCandidate(domainURL, "DOMAIN", true, false); err != nil {
			return err
		}
	}
	if err := addCandidate(cfg.Server.Primary, "cli.yml server.primary", false, false); err != nil {
		return err
	}
	if err := addCandidate(OfficialSite, "OfficialSite", false, false); err != nil {
		return err
	}
	theme := strings.ToLower(strings.TrimSpace(cfg.TUI.Theme))
	if theme != "dark" && theme != "light" && theme != "system" {
		theme = "dark"
	}
	client, trace, err := newHTTPClient(cfg, language)
	if err != nil {
		return withCLIExitCode(78, localizedServerSettingsFailure(language, err))
	}
	if cfg.Output.Verbose && !cfg.Output.Quiet {
		defer func() {
			if detailErr := writeVerboseDetails(stderr, trace, language); detailErr != nil && runErr == nil {
				runErr = detailErr
			}
		}()
	}
	var discovery discoveryResponse
	selectedCandidate, discovery, triedURLs, resolveErr := resolveServerAddressCandidates(client, serverCandidates, language)
	if resolveErr != nil {
		return withCLIExitCode(69, resolveErr)
	}
	if selectedCandidate != nil {
		server = selectedCandidate.URL
		serverFlagSelected = selectedCandidate.Persist
	}
	if selectedCandidate == nil {
		if displayMode == display.DisplayModeTUI {
			if terminal, ok := stdout.(*os.File); ok && terminal == os.Stdout && environment.IsTerminal && !environment.IsDumbTerminal() {
				server, setupToken, err = runServerSetupWizardTUI(input, stdout, cfg, configPath, language, theme)
			} else {
				server, err = runServerSetupWizard(input, stdout, cfg, configPath, language)
			}
		} else if displayMode == display.DisplayModeGUI {
			server, setupToken, err = runServerSetupWizardGUI(cfg, configPath, language)
		} else if environment.IsTerminal && !environment.IsDumbTerminal() {
			server, err = runServerSetupWizard(input, stdout, cfg, configPath, language)
		} else if len(triedURLs) > 0 {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.server_candidates_failed", map[string]any{"urls": strings.Join(triedURLs, ", ")})))
		} else if !commandProvided && displayMode == display.DisplayModeHeadless {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.headless_setup_required", nil)))
		} else {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.server_required", nil)))
		}
		if err != nil {
			return localizeSetupError(err, language)
		}
		discovery, err = discoverAPIVersion(client, server, language)
		if err != nil || !discoveryMatchesProject(discovery) {
			return withCLIExitCode(69, errors.New(i18n.T(language, "client.messages.setup_server_not_compatible", nil)))
		}
	}
	if serverFlagSelected && (strings.TrimSpace(cfg.Server.Primary) == "" || !isValidServerURL(strings.TrimSpace(cfg.Server.Primary))) {
		cfg.Server.Primary = server
		if err := saveConfig(cfg, configPath); err != nil {
			return withCLIExitCode(74, localizedClientFailure(language, "config_save_failed", err))
		}
	}
	storedToken := strings.TrimSpace(cfg.Auth.Token)
	if strings.TrimSpace(cfg.Auth.TokenFile) != "" {
		fileToken, readErr := readTokenFile(cfg.Auth.TokenFile)
		if readErr != nil {
			return withCLIExitCode(66, localizedClientFailure(language, "configured_token_read_failed", readErr))
		}
		storedToken = fileToken
	}
	token := strings.TrimSpace(os.Getenv("ZIPCODES_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("TOKEN"))
	}
	if token == "" {
		token = setupToken
		if token == "" {
			token = storedToken
		}
	}
	if tokenFlagProvided {
		if strings.TrimSpace(*tokenFlag) == "" {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.empty_token", nil)))
		}
		token = strings.TrimSpace(*tokenFlag)
	}
	if strings.TrimSpace(*tokenFileFlag) != "" && !tokenFlagProvided {
		fileToken, readErr := readTokenFile(*tokenFileFlag)
		if readErr != nil {
			return withCLIExitCode(66, localizedClientFailure(language, "token_read_failed", readErr))
		}
		token = fileToken
	}
	if debugEnabled && !cfg.Output.Quiet {
		serverURL, _ := url.Parse(server)
		_, _ = fmt.Fprintln(stderr, formatClientDebugStatus(language, name, displayModeName(displayMode), serverURL.Host, discovery.Data.API.CurrentVersion))
	}
	if debugEnabled {
		serverURL, _ := url.Parse(server)
		writeClientLog("debug", "%s", formatClientDebugStatus(language, name, displayModeName(displayMode), serverURL.Host, discovery.Data.API.CurrentVersion))
	}
	if updateAction == "check" {
		return reportCLIUpdate(stdout, reportedVersion, discovery, runtime.GOOS, runtime.GOARCH, language)
	}
	updateInfo, updateAvailable := cliUpdateForPlatform(discovery, runtime.GOOS, runtime.GOARCH, reportedVersion)
	if updateAction == "yes" {
		if !updateAvailable {
			_, err := fmt.Fprintln(stdout, i18n.T(language, "client.messages.no_update", nil))
			return localizedOutputFailure(language, err)
		}
		if err := updateCLI(client, server, discovery.Data.API.CurrentVersion, token, updateInfo, reportedVersion, runtime.GOOS, runtime.GOARCH, language); err != nil {
			return err
		}
		return restartUpdatedCLI(reportedVersion, language)
	}
	if updateAvailable && updateAction == "" {
		if shouldPromptForCLIUpdate(environment, updateAction, displayMode) {
			accepted, promptErr := promptForCLIUpdate(input, stdout, updateInfo.Version, language)
			if promptErr != nil {
				return promptErr
			}
			if accepted {
				if err := updateCLI(client, server, discovery.Data.API.CurrentVersion, token, updateInfo, reportedVersion, runtime.GOOS, runtime.GOARCH, language); err != nil {
					return err
				}
				return restartUpdatedCLI(reportedVersion, language)
			}
		} else if shouldAutoUpdateCLI(cfg.Update.Auto, environment, updateAction, displayMode) {
			if err := updateCLI(client, server, discovery.Data.API.CurrentVersion, token, updateInfo, reportedVersion, runtime.GOOS, runtime.GOARCH, language); err != nil {
				return err
			}
			return restartUpdatedCLI(reportedVersion, language)
		}
	}
	if minimum := strings.TrimSpace(discovery.Data.CLIMinVersion); minimum != "" && cliVersionBelowMinimum(reportedVersion, minimum) {
		if err := writeCLIUpdateEvent(stderr, "cli.update_forced", map[string]string{"current_version": reportedVersion, "minimum": minimum}, language); err != nil {
			return withCLIExitCode(74, err)
		}
		return errors.New(i18n.T(language, "client.messages.cli_too_old", map[string]any{"minimum": minimum, "binary": name}))
	}
	if token != "" {
		if err := validateAPIToken(client, server, discovery.Data.API.CurrentVersion, token, language); err != nil {
			return err
		}
		if tokenFlagProvided {
			shouldSave := storedToken == ""
			if storedToken != "" && storedToken != token {
				if err := validateAPIToken(client, server, discovery.Data.API.CurrentVersion, storedToken, language); errors.Is(err, errInvalidAPIToken) {
					shouldSave = true
				} else if err != nil {
					return err
				}
			}
			if shouldSave {
				cfg.Auth.Token = token
				if err := saveConfig(cfg, configPath); err != nil {
					return withCLIExitCode(74, localizedClientFailure(language, "config_save_failed", err))
				}
			}
		}
	}
	if apiCommand {
		body := ""
		if flags.NArg() == 4 {
			body = flags.Arg(3)
		}
		var output bytes.Buffer
		if err := runAPICommand(client, server, flags.Arg(1), flags.Arg(2), body, token, &output, language); err != nil {
			return err
		}
		var saveErr error
		issuedToken := ""
		if token == "" && strings.TrimSpace(cfg.Auth.Token) == "" {
			issuedToken = issuedOwnerToken(output.Bytes())
		}
		if issuedToken != "" {
			cfg.Auth.Token = issuedToken
			saveErr = saveConfig(cfg, configPath)
		}
		outputFormat := "plain"
		if json.Valid(output.Bytes()) {
			outputFormat = "json"
		}
		if err := writeCLIOutputWithInput(input, stdout, stderr, output.Bytes(), cfg.Output.Pager, outputFormat, language); err != nil {
			return err
		}
		if saveErr != nil {
			return withCLIExitCode(74, localizedClientFailure(language, "config_save_failed", saveErr))
		}
		if issuedToken != "" {
			if _, err := fmt.Fprintln(stderr, i18n.T(language, "client.messages.owner_token_saved", map[string]any{"path": configPath})); err != nil {
				return withCLIExitCode(74, localizedOutputFailure(language, err))
			}
		}
		return nil
	}
	if projectCommand {
		commandArgs := flags.Args()
		if bareSearchCommand {
			commandArgs = append([]string{"search"}, commandArgs...)
		}
		path, err := zipCommandPath(commandArgs, discovery.Data.API.CurrentVersion, language)
		if err != nil {
			return withCLIExitCode(2, err)
		}
		if searchCommand {
			parsedPath, err := url.Parse(path)
			if err != nil {
				return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.invalid_search_limit", nil)))
			}
			query := parsedPath.Query()
			query.Set("limit", strconv.Itoa(effectiveSearchLimit))
			parsedPath.RawQuery = query.Encode()
			path = parsedPath.String()
		}
		var output bytes.Buffer
		if err := runAPICommand(client, server, http.MethodGet, path, "", token, &output, language); err != nil {
			return err
		}
		outputFormat := "plain"
		if json.Valid(output.Bytes()) {
			outputFormat = "json"
		}
		return writeCLIOutputWithInput(input, stdout, stderr, output.Bytes(), cfg.Output.Pager, outputFormat, language)
	}
	if displayMode == display.DisplayModeTUI || displayMode == display.DisplayModeGUI {
		if err := printClientStartupBanner(name, Version, server, language, stdout, colorEnabled, cfg.Output.Emoji); err != nil {
			return withCLIExitCode(74, localizedOutputFailure(language, err))
		}
	}
	if displayMode == display.DisplayModeTUI {
		bannerTitle, bannerFancyTitle, bannerServer, bannerFancyServer := clientBannerHeaders(name, Version, server, language)
		return runTUIWithWriters(client, server, discovery.Data.API.CurrentVersion, input, stdout, stderr, theme, token, clientPreferences{
			language: language, colorMode: colorMode, mouse: cfg.TUI.Mouse, unicode: cfg.TUI.Unicode,
			bannerTitle: bannerTitle, bannerFancyTitle: bannerFancyTitle,
			bannerServer: bannerServer, bannerFancyServer: bannerFancyServer,
			bannerEmojis: outpututil.EmojiEnabledWithSetting(cfg.Output.Emoji),
		})
	}
	if displayMode == display.DisplayModeGUI {
		return runGUIWithToken(client, server, discovery.Data.API.CurrentVersion, theme, language, token, cfg, configPath)
	}
	if !commandProvided {
		flags.Usage()
		return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.interactive_required", nil)))
	}
	lookupCode := flags.Arg(0)
	if explicitLookupCommand {
		if flags.NArg() != 2 || !zipPattern.MatchString(flags.Arg(1)) {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.usage_lookup", nil)))
		}
		lookupCode = flags.Arg(1)
	}
	body, err := lookupZipWithToken(client, server, discovery.Data.API.CurrentVersion, lookupCode, token, language)
	if err != nil {
		return err
	}
	format := strings.ToLower(strings.TrimSpace(cfg.Output.Format))
	if format == "" {
		format = "table"
	}
	if strings.TrimSpace(*formatFlag) != "" {
		format = strings.ToLower(strings.TrimSpace(*formatFlag))
	}
	if envFormat := strings.TrimSpace(os.Getenv("ZIPCODES_OUTPUT_FORMAT")); envFormat != "" && strings.TrimSpace(*formatFlag) == "" {
		format = strings.ToLower(envFormat)
	}
	var output bytes.Buffer
	if err := writeLookupFormatLocalized(&output, body, format, language, colorEnabled, theme); err != nil {
		return err
	}
	return writeCLIOutputWithInput(input, stdout, stderr, output.Bytes(), cfg.Output.Pager, format, language)
}

func hasLeadingOptionTerminator(args []string, valueFlags map[string]struct{}) bool {
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--" {
			return true
		}
		if !strings.HasPrefix(argument, "-") || argument == "-" {
			return false
		}
		nameValue := strings.TrimLeft(argument, "-")
		if strings.Contains(nameValue, "=") {
			nameValue = strings.SplitN(nameValue, "=", 2)[0]
		}
		if _, consumesNext := valueFlags[nameValue]; consumesNext && !strings.Contains(argument, "=") {
			index++
		}
	}
	return false
}

func resolveCLIHelpLanguage(args []string) string {
	var language string
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--" {
			break
		}
		for _, flagName := range []string{"--" + clientcommand.FlagLanguage, "-" + clientcommand.FlagLanguage} {
			if argument == flagName && index+1 < len(args) {
				language = args[index+1]
				index++
				break
			}
			if strings.HasPrefix(argument, flagName+"=") {
				language = strings.TrimPrefix(argument, flagName+"=")
			}
		}
	}
	return resolveClientLanguage(language, "")
}

func isZIPCommand(value string) bool {
	return clientcommand.IsZIP(strings.ToLower(strings.TrimSpace(value)))
}

func zipCommandPath(args []string, apiVersion string, languages ...string) (string, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(args) == 0 {
		return "", errors.New(i18n.T(language, "client.messages.zip_command_required", nil))
	}
	command, values := strings.ToLower(strings.TrimSpace(args[0])), args[1:]
	base := "/api/" + apiVersion + "/zipcodes"
	query := url.Values{}
	switch command {
	case "lookup":
		if len(values) != 1 || !zipPattern.MatchString(values[0]) {
			return "", errors.New(i18n.T(language, "client.messages.usage_lookup", nil))
		}
		return base + "/" + values[0], nil
	case "search", "autocomplete":
		if len(values) == 0 {
			return "", errors.New(i18n.T(language, "client.messages.usage_query", map[string]any{"command": command}))
		}
		query.Set("q", strings.Join(values, " "))
		return base + "/" + command + "?" + query.Encode(), nil
	case "nearby":
		if len(values) == 0 || len(values) > 2 || !zipPattern.MatchString(values[0]) {
			return "", errors.New(i18n.T(language, "client.messages.usage_nearby", nil))
		}
		query.Set("zip", values[0])
		if len(values) == 2 {
			query.Set("radius", values[1])
		}
		return base + "/nearby?" + query.Encode(), nil
	case "city":
		if len(values) == 0 {
			return "", errors.New(i18n.T(language, "client.messages.usage_city", nil))
		}
		return base + "/city/" + url.PathEscape(strings.Join(values, " ")), nil
	case "state":
		if len(values) != 1 || len(values[0]) != 2 || !asciiLetters(values[0]) {
			return "", errors.New(i18n.T(language, "client.messages.usage_state", nil))
		}
		return base + "/state/" + url.PathEscape(strings.ToUpper(values[0])), nil
	case "stats", "random":
		if len(values) != 0 {
			return "", errors.New(i18n.T(language, "client.messages.usage_no_arguments", map[string]any{"command": command}))
		}
		return base + "/" + command, nil
	case "dataset":
		if len(values) != 0 {
			return "", errors.New(i18n.T(language, "client.messages.usage_dataset", nil))
		}
		return base + ".json", nil
	default:
		return "", errors.New(i18n.T(language, "client.messages.unknown_zip_command", nil))
	}
}

func asciiLetters(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') {
			return false
		}
	}
	return true
}

func runAPICommand(client *http.Client, server, method, endpointPath, body, token string, output io.Writer, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return withCLIExitCode(2, errors.New(i18n.T(language, "client.api.invalid_method", nil)))
	}
	parsed, err := url.ParseRequestURI(endpointPath)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" || !strings.HasPrefix(parsed.Path, "/api/") {
		return withCLIExitCode(2, errors.New(i18n.T(language, "client.api.invalid_path", nil)))
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return withCLIExitCode(2, errors.New(i18n.T(language, "client.api.invalid_path", nil)))
		}
	}
	requestURL := strings.TrimRight(server, "/") + parsed.RequestURI()
	request, err := http.NewRequest(method, requestURL, strings.NewReader(body))
	if err != nil {
		return localizedClientFailure(language, "api_request_build_failed", err)
	}
	request.Header.Set("Accept", "application/json")
	setClientLanguage(request, languages...)
	request.Header.Set("User-Agent", projectName+"-cli/"+displayVersion(Version, CommitID))
	if body != "" {
		if !json.Valid([]byte(body)) {
			return withCLIExitCode(65, errors.New(i18n.T(language, "client.api.invalid_body", nil)))
		}
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return withCLIExitCode(69, errors.New(i18n.T(language, "client.messages.api_request_failed", nil)))
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 8<<20+1))
	if err != nil {
		return errors.New(i18n.T(language, "client.messages.api_response_read_failed", nil))
	}
	if len(data) > 8<<20 {
		return errors.New(i18n.T(language, "client.messages.api_response_too_large", nil))
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return cliHTTPError(response.StatusCode, apiErrorMessage(data), language)
	}
	if json.Valid(data) {
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, data, "", "  "); err != nil {
			return errors.New(i18n.T(language, "client.messages.api_response_format_failed", nil))
		}
		data = append(formatted.Bytes(), '\n')
	}
	if _, err := output.Write(data); err != nil {
		return withCLIExitCode(74, localizedOutputFailure(language, err))
	}
	return nil
}

func apiErrorMessage(data []byte) string {
	var response struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &response) != nil {
		return ""
	}
	if message := strings.TrimSpace(response.Message); message != "" {
		return message
	}
	return ""
}

func cliUpdateForPlatform(discovery discoveryResponse, goos, goarch, currentVersion string) (cliVersionInfo, bool) {
	platform := goos + "-" + goarch
	info, ok := discovery.Data.CLIVersions[platform]
	if !ok || !validCLIVersion(info.Version) || !cliVersionNeedsUpdate(currentVersion, info.Version) || !validSHA256(info.SHA256) {
		return cliVersionInfo{}, false
	}
	return info, true
}

func validCLIVersion(value string) bool {
	_, valid := parseCLIVersion(value)
	return valid
}

type cliVersionFormat uint8

const (
	cliVersionInvalid cliVersionFormat = iota
	cliVersionStable
	cliVersionTimestampBeta
	cliVersionSemverBeta
	cliVersionDevel
)

type parsedCLIVersion struct {
	format cliVersionFormat
	major  int
	minor  int
	patch  int
	value  string
}

var (
	cliStableVersionPattern      = regexp.MustCompile(`^(?:v|V)?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	cliSemverBetaPattern         = regexp.MustCompile(`^(?:v|V)?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta$`)
	cliTimestampBetaPattern      = regexp.MustCompile(`^[0-9]{14}-beta$`)
	cliDevelCommitVersionPattern = regexp.MustCompile(`^[0-9a-f]{7}$`)
)

func parseCLIVersion(value string) (parsedCLIVersion, bool) {
	value = strings.TrimSpace(value)
	if cliDevelCommitVersionPattern.MatchString(value) {
		return parsedCLIVersion{format: cliVersionDevel, value: value}, true
	}
	if cliTimestampBetaPattern.MatchString(value) {
		if _, err := time.ParseInLocation("20060102150405", strings.TrimSuffix(value, "-beta"), time.UTC); err != nil {
			return parsedCLIVersion{}, false
		}
		return parsedCLIVersion{format: cliVersionTimestampBeta, value: value}, true
	}
	if matches := cliStableVersionPattern.FindStringSubmatch(value); matches != nil {
		major, majorErr := strconv.Atoi(matches[1])
		minor, minorErr := strconv.Atoi(matches[2])
		patch, patchErr := strconv.Atoi(matches[3])
		if majorErr != nil || minorErr != nil || patchErr != nil {
			return parsedCLIVersion{}, false
		}
		return parsedCLIVersion{format: cliVersionStable, major: major, minor: minor, patch: patch}, true
	}
	if matches := cliSemverBetaPattern.FindStringSubmatch(value); matches != nil {
		major, majorErr := strconv.Atoi(matches[1])
		minor, minorErr := strconv.Atoi(matches[2])
		patch, patchErr := strconv.Atoi(matches[3])
		if majorErr != nil || minorErr != nil || patchErr != nil {
			return parsedCLIVersion{}, false
		}
		return parsedCLIVersion{format: cliVersionSemverBeta, major: major, minor: minor, patch: patch}, true
	}
	return parsedCLIVersion{}, false
}

func cliVersionNeedsUpdate(current, published string) bool {
	currentVersion, currentOK := parseCLIVersion(current)
	publishedVersion, publishedOK := parseCLIVersion(published)
	if !publishedOK {
		return false
	}
	if !currentOK || currentVersion.format != publishedVersion.format {
		return true
	}
	if currentVersion.format == cliVersionDevel {
		return currentVersion.value != publishedVersion.value
	}
	return compareParsedCLIVersions(publishedVersion, currentVersion) > 0
}

func cliVersionBelowMinimum(current, minimum string) bool {
	currentVersion, currentOK := parseCLIVersion(current)
	minimumVersion, minimumOK := parseCLIVersion(minimum)
	if !minimumOK {
		return false
	}
	if !currentOK || currentVersion.format != minimumVersion.format {
		return true
	}
	if currentVersion.format == cliVersionDevel {
		return currentVersion.value != minimumVersion.value
	}
	return compareParsedCLIVersions(currentVersion, minimumVersion) < 0
}

func reportCLIUpdate(stdout io.Writer, currentVersion string, discovery discoveryResponse, goos, goarch string, languages ...string) error {
	language := resolveClientLanguage(firstLanguage(languages), "")
	info, available := cliUpdateForPlatform(discovery, goos, goarch, currentVersion)
	if !available {
		_, err := fmt.Fprintln(stdout, i18n.T(language, "client.messages.no_update", nil))
		return localizedOutputFailure(language, err)
	}
	_, err := fmt.Fprintln(stdout, i18n.T(language, "client.messages.update_available", map[string]any{
		"version": info.Version, "current": currentVersion, "binary": filepath.Base(os.Args[0]),
	}))
	return localizedOutputFailure(language, err)
}

func shouldPromptForCLIUpdate(environment display.DisplayEnv, updateAction string, mode display.DisplayMode) bool {
	return updateAction == "" && (mode == display.DisplayModeGUI || environment.IsTerminal && !environment.IsDumbTerminal())
}

func shouldAutoUpdateCLI(configured bool, environment display.DisplayEnv, updateAction string, mode display.DisplayMode) bool {
	return configured && updateAction == "" && !shouldPromptForCLIUpdate(environment, updateAction, mode)
}

func promptForCLIUpdate(input io.Reader, output io.Writer, latest string, languages ...string) (bool, error) {
	language := resolveClientLanguage(firstLanguage(languages), "")
	if _, err := fmt.Fprint(output, i18n.T(language, "client.messages.update_prompt", map[string]any{"version": latest})); err != nil {
		return false, localizedOutputFailure(language, err)
	}
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, localizedClientFailure(language, "input_read_failed", err)
	}
	return config.IsTruthy(line), nil
}

func firstLanguage(languages []string) string {
	if len(languages) == 0 {
		return ""
	}
	return languages[0]
}

func normalizeBooleanFlagArgs(args []string, names ...string) []string {
	booleanNames := make(map[string]struct{}, len(names))
	for _, name := range names {
		booleanNames[name] = struct{}{}
	}
	result := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if _, ok := booleanNames[argument]; ok && index+1 < len(args) {
			if _, valid := parseTruthy(args[index+1]); valid {
				result = append(result, argument+"="+args[index+1])
				index++
				continue
			}
		}
		result = append(result, argument)
	}
	return result
}

func resolveClientLanguage(flagLanguage, configLanguage string) string {
	return i18n.ResolveCLI(flagLanguage, configLanguage)
}

func resolveColorMode(flagValue, outputEnv, configValue string) string {
	for _, candidate := range []string{flagValue, outputEnv, configValue} {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate != "" && candidate != "auto" {
			if _, err := config.ParseBool(candidate, false); err != nil {
				continue
			}
			return candidate
		}
	}
	return "auto"
}

func validColorMode(value string) bool {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "auto") {
		return true
	}
	_, err := config.ParseBool(value, false)
	return value != "" && err == nil
}

func resolveColorEnabled(mode string, writer io.Writer, language string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto":
		return outpututil.ColorEnabledWithSetting(nil, "", "auto", writer, os.Getenv("NO_COLOR"), os.Getenv("TERM")), nil
	default:
		if mode != "" {
			if _, err := config.ParseBool(mode, false); err == nil {
				return outpututil.ColorEnabledWithSetting(nil, "", mode, writer, os.Getenv("NO_COLOR"), os.Getenv("TERM")), nil
			}
		}
		return false, errors.New(i18n.T(language, "client.messages.invalid_color_mode", map[string]any{"value": mode}))
	}
}

func displayModeName(mode display.DisplayMode) string {
	switch mode {
	case display.DisplayModeGUI:
		return "gui"
	case display.DisplayModeTUI:
		return "tui"
	case display.DisplayModeCLI:
		return "cli"
	default:
		return "headless"
	}
}

func isValidServerURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil
}

type serverAddressCandidate struct {
	URL      string
	Source   string
	Explicit bool
	Persist  bool
}

func domainServerURL(domain, port string) (string, error) {
	domain = strings.TrimSpace(domain)
	port = strings.TrimSpace(port)
	if domain == "" {
		return "", nil
	}
	if strings.Contains(domain, "://") {
		if !isValidServerURL(domain) {
			return "", errors.New("DOMAIN is not an absolute HTTP URL")
		}
		return domain, nil
	}
	if strings.ContainsAny(domain, "/?#@") {
		return "", errors.New("DOMAIN must be a host or absolute URL")
	}
	if port != "" {
		parsedPort, err := strconv.Atoi(port)
		if err != nil || parsedPort < 1 || parsedPort > 65535 {
			return "", errors.New("PORT is outside the valid range")
		}
	}
	host := strings.Trim(domain, "[]")
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		if port != "" && port != "80" {
			host = net.JoinHostPort(ip.String(), port)
		} else {
			host = "[" + ip.String() + "]"
		}
	} else if port != "" && port != "80" {
		host = net.JoinHostPort(host, port)
	}
	scheme := "https"
	if port == "80" {
		scheme = "http"
	}
	value := (&url.URL{Scheme: scheme, Host: host}).String()
	if !isValidServerURL(value) {
		return "", errors.New("DOMAIN did not produce a valid server URL")
	}
	return value, nil
}

func resolveServerAddressCandidates(client *http.Client, candidates []serverAddressCandidate, languages ...string) (*serverAddressCandidate, discoveryResponse, []string, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	tried := make([]string, 0, len(candidates))
	for index := range candidates {
		candidate := candidates[index]
		discovery, err := discoverAPIVersion(client, candidate.URL, language)
		if err == nil && discovery.Data.Name == projectName {
			return &candidate, discovery, tried, nil
		}
		if candidate.Explicit {
			return nil, discoveryResponse{}, tried, errors.New(i18n.T(language, "client.messages.server_source_failed", map[string]any{"source": candidate.Source}))
		}
		tried = append(tried, displayServerURL(candidate.URL))
	}
	return nil, discoveryResponse{}, tried, nil
}

func displayServerURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func discoveryMatchesProject(discovery discoveryResponse) bool {
	return discovery.OK && discovery.Data.Name == projectName
}

func issuedOwnerToken(response []byte) string {
	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			OwnerToken string `json:"owner_token"`
		} `json:"data"`
	}
	if json.Unmarshal(response, &envelope) != nil || !envelope.OK || !strings.HasPrefix(envelope.Data.OwnerToken, "own_") {
		return ""
	}
	return envelope.Data.OwnerToken
}

func selectClientDisplayMode(configured string, environment display.DisplayEnv, commandProvided, guiAvailable bool, languages ...string) (display.DisplayMode, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if commandProvided {
		return display.DisplayModeCLI, nil
	}
	configured = strings.ToLower(strings.TrimSpace(configured))
	if configured == "" {
		configured = "auto"
	}
	switch configured {
	case "auto":
		if environment.HasDisplay && !environment.IsSSH && !environment.IsMosh && guiAvailable {
			return display.DisplayModeGUI, nil
		}
		if environment.IsTerminal && !environment.IsDumbTerminal() {
			return display.DisplayModeTUI, nil
		}
		if environment.Mode == display.DisplayModeCLI {
			return display.DisplayModeCLI, nil
		}
		return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.cli_interactive_required", nil))
	case "tui":
		if !environment.IsTerminal || environment.IsDumbTerminal() {
			return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.tui_interactive_required", nil))
		}
		return display.DisplayModeTUI, nil
	case "gui":
		if !environment.HasDisplay {
			return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.gui_no_display", nil))
		}
		if environment.IsSSH || environment.IsMosh {
			return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.gui_remote_session", nil))
		}
		if !guiAvailable {
			return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.gui_build_unavailable", nil))
		}
		return display.DisplayModeGUI, nil
	default:
		return display.DisplayModeHeadless, errors.New(i18n.T(language, "client.messages.display_mode_invalid", nil))
	}
}

func runServerSetupWizard(input io.Reader, output io.Writer, cfg *cliConfig, configPath, language string) (string, error) {
	if _, err := fmt.Fprintf(output, "%s\n%s: ", i18n.T(language, "client.setup.welcome", nil), i18n.T(language, "client.setup.server", nil)); err != nil {
		return "", localizedOutputFailure(language, err)
	}
	line, err := readSetupLine(input)
	if err != nil {
		return "", localizedClientFailure(language, "input_read_failed", err)
	}
	server := strings.TrimSpace(line)
	if server == "" {
		return "", errors.New(i18n.T(language, "client.setup.cancel", nil))
	}
	if !isValidServerURL(server) {
		return "", errors.New(i18n.T(language, "client.setup.invalid_server", nil))
	}
	client, _, err := newHTTPClient(cfg, language)
	if err != nil {
		return "", err
	}
	discovery, err := discoverAPIVersion(client, server, language)
	if err != nil {
		return "", localizedClientFailure(language, "server_test_failed", err)
	}
	if !discoveryMatchesProject(discovery) {
		return "", errors.New(i18n.T(language, "client.messages.setup_server_not_compatible", nil))
	}
	if _, err := fmt.Fprintf(output, "%s: ", i18n.T(language, "client.setup.token", nil)); err != nil {
		return "", localizedOutputFailure(language, err)
	}
	var tokenLine string
	if file, ok := input.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		secret, readErr := term.ReadPassword(int(file.Fd()))
		_, _ = fmt.Fprintln(output)
		if readErr != nil {
			return "", localizedClientFailure(language, "input_read_failed", readErr)
		}
		tokenLine = string(secret)
	} else {
		tokenLine, err = readSetupLine(input)
		if err != nil {
			return "", localizedClientFailure(language, "input_read_failed", err)
		}
	}
	token := strings.TrimSpace(tokenLine)
	if token != "" {
		if err := validateAPIToken(client, server, discovery.Data.API.CurrentVersion, token, language); err != nil {
			return "", err
		}
	}
	save, err := promptSetupChoice(input, output, i18n.T(language, "client.setup.save", nil), true, language)
	if err != nil {
		return "", err
	}
	setAsDefault := false
	setAsDefault, err = promptSetupChoice(input, output, i18n.T(language, "client.setup.set_default", nil), false, language)
	if err != nil {
		return "", err
	}
	cfg.Server.Primary = server
	cfg.Auth.Token = token
	if save {
		if err := saveSetupConnection(cfg, configPath, server, token, setAsDefault); err != nil {
			return "", localizedClientFailure(language, "config_save_failed", err)
		}
	}
	return server, nil
}

func promptSetupChoice(input io.Reader, output io.Writer, label string, defaultValue bool, languages ...string) (bool, error) {
	choice := "y/N"
	if defaultValue {
		choice = "Y/n"
	}
	if _, err := fmt.Fprintf(output, "%s [%s]: ", label, choice); err != nil {
		return false, localizedOutputFailure(firstLanguage(languages), err)
	}
	line, err := readSetupLine(input)
	if err != nil {
		return false, localizedClientFailure(firstLanguage(languages), "input_read_failed", err)
	}
	value := strings.ToLower(strings.TrimSpace(line))
	switch value {
	case "":
		return defaultValue, nil
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return false, errors.New(i18n.T(firstLanguage(languages), "client.messages.invalid_yes_no_answer", nil))
	}
}

func readSetupLine(input io.Reader) (string, error) {
	var line strings.Builder
	buffer := []byte{0}
	for {
		count, err := input.Read(buffer)
		if count > 0 {
			if buffer[0] == '\n' {
				return strings.TrimSuffix(line.String(), "\r"), nil
			}
			line.WriteByte(buffer[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return strings.TrimSuffix(line.String(), "\r"), nil
			}
			return "", err
		}
	}
}

func runServerSetupWizardTUI(input io.Reader, output io.Writer, cfg *cliConfig, configPath, language, theme string) (string, string, error) {
	var discovery discoveryResponse
	client, _, err := newHTTPClient(cfg, language)
	if err != nil {
		return "", "", err
	}
	result, err := clienttui.RunSetupWithOptions(input, output, theme, func(server, token string) error {
		if !isValidServerURL(server) {
			return errors.New(i18n.T(language, "client.setup.invalid_server", nil))
		}
		var discoverErr error
		discovery, discoverErr = discoverAPIVersion(client, server, language)
		if discoverErr != nil {
			return localizedClientFailure(language, "server_test_failed", discoverErr)
		}
		if !discoveryMatchesProject(discovery) {
			return errors.New(i18n.T(language, "client.messages.setup_server_not_compatible", nil))
		}
		if token != "" {
			return localizeSetupCheckError(validateAPIToken(client, server, discovery.Data.API.CurrentVersion, token, language), language)
		}
		return nil
	}, language)
	if err != nil {
		return "", "", localizeTUIRuntimeError(err, language)
	}
	if result.SaveConfig {
		if err := saveSetupConnection(cfg, configPath, result.Server, result.Token, result.SetAsDefault); err != nil {
			return "", "", localizedClientFailure(language, "config_save_failed", err)
		}
	}
	return result.Server, result.Token, nil
}

func localizeSetupCheckError(err error, language string) error {
	if errors.Is(err, errInvalidAPIToken) {
		return localizedClientError{
			message: i18n.T(language, "client.messages.invalid_api_token", nil),
			cause:   err,
		}
	}
	return err
}

func runServerSetupWizardGUI(cfg *cliConfig, configPath, language string) (string, string, error) {
	if !clientgui.IsGUIAvailable() {
		return "", "", clientgui.ErrUnavailable
	}
	startOnLogin, err := startAtLoginEnabled()
	if err != nil {
		return "", "", localizedClientFailure(language, "login_startup_read_failed", err)
	}
	client, _, err := newHTTPClient(cfg, language)
	if err != nil {
		return "", "", err
	}
	var selected guiConnection
	options := clientgui.Options{
		Title:        clientWindowTitle(language, "setup"),
		Language:     language,
		ServerURL:    strings.TrimSpace(cfg.Server.Primary),
		Token:        strings.TrimSpace(cfg.Auth.Token),
		StartOnLogin: startOnLogin,
		SetupMode:    true,
		Lookup: func(string) (string, error) {
			return "", errors.New(i18n.T(language, "client.messages.setup_lookup_unavailable", nil))
		},
		TestConnection: func(server, token string) error {
			if !isValidServerURL(server) {
				return errors.New(i18n.T(language, "client.setup.invalid_server", nil))
			}
			discovery, err := discoverAPIVersion(client, server, language)
			if err != nil {
				return localizedClientFailure(language, "server_test_failed", err)
			}
			if !discoveryMatchesProject(discovery) {
				return errors.New(i18n.T(language, "client.messages.setup_server_not_compatible", nil))
			}
			if strings.TrimSpace(token) != "" {
				if err := validateAPIToken(client, server, discovery.Data.API.CurrentVersion, strings.TrimSpace(token), language); err != nil {
					return localizeSetupCheckError(err, language)
				}
			}
			return nil
		},
		Connect: func(connection clientgui.Connection) error {
			if connection.StartOnLogin && !connection.SaveConfig {
				return errors.New(i18n.T(language, "client.messages.autostart_requires_config_save", nil))
			}
			selected = guiConnection{server: strings.TrimSpace(connection.ServerURL), token: strings.TrimSpace(connection.Token)}
			return nil
		},
		SaveConnection: func(connection clientgui.Connection) error {
			return saveGUIConnection(cfg, configPath, language, connection)
		},
	}
	if err := clientgui.Run(options); err != nil {
		return "", "", localizeSetupError(localizeGUIRuntimeError(err, language), language)
	}
	if selected.server == "" {
		return "", "", errors.New(i18n.T(language, "client.messages.gui_setup_closed", nil))
	}
	return selected.server, selected.token, nil
}

type guiConnection struct {
	server string
	token  string
}

func clientWindowTitle(language, screen string) string {
	return i18n.T(language, "client."+screen+".title", nil)
}

func localizeSetupError(err error, language string) error {
	switch {
	case errors.Is(err, clientgui.ErrSetupCancelled), errors.Is(err, clienttui.ErrSetupCancelled):
		return errors.New(i18n.T(language, "client.setup.cancel", nil))
	case errors.Is(err, clientgui.ErrUnavailable):
		return errors.New(i18n.T(language, "client.messages.gui_build_unavailable", nil))
	default:
		return err
	}
}

func localizeTUIRuntimeError(err error, language string) error {
	if err == nil || errors.Is(err, clienttui.ErrSetupCancelled) {
		return err
	}
	var localized localizedClientError
	if errors.As(err, &localized) {
		return err
	}
	return localizedClientFailure(language, "input_read_failed", err)
}

func localizeGUIRuntimeError(err error, language string) error {
	if err == nil || errors.Is(err, clientgui.ErrSetupCancelled) {
		return err
	}
	var localized localizedClientError
	if errors.As(err, &localized) {
		return err
	}
	return localizedClientError{
		message: i18n.T(language, "client.messages.system_error", nil),
		cause:   err,
	}
}

type startOnLoginError struct {
	message string
	cause   error
}

func (err startOnLoginError) Error() string { return err.message }

func (err startOnLoginError) Unwrap() error { return err.cause }

func (err startOnLoginError) Is(target error) bool {
	return target == clientgui.ErrStartOnLoginFailed
}

type guiSession struct {
	mu           sync.RWMutex
	server       string
	token        string
	apiVersion   string
	testedServer string
	testedToken  string
	testedAPI    string
}

func (session *guiSession) current() (string, string, string) {
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.server, session.token, session.apiVersion
}

func (session *guiSession) projectCommandPath(command, input string, languages ...string) (string, error) {
	_, _, apiVersion := session.current()
	return zipCommandPath(append([]string{command}, strings.Fields(input)...), apiVersion, languages...)
}

func runGUIWithToken(client *http.Client, server, apiVersion, theme, language, token string, cfg *cliConfig, configPath string) error {
	if !clientgui.IsGUIAvailable() {
		return clientgui.ErrUnavailable
	}
	startOnLogin, err := startAtLoginEnabled()
	if err != nil {
		return localizedClientFailure(language, "login_startup_read_failed", err)
	}
	session := &guiSession{server: server, token: token, apiVersion: apiVersion}
	err = clientgui.Run(clientgui.Options{
		Title:        clientWindowTitle(language, "menu"),
		Language:     language,
		ServerURL:    server,
		Token:        token,
		StartOnLogin: startOnLogin,
		Lookup: func(code string) (string, error) {
			currentServer, currentToken, currentAPI := session.current()
			result, err := lookupZipWithToken(client, currentServer, currentAPI, code, currentToken, language)
			if err != nil {
				return "", err
			}
			var formatted strings.Builder
			if err := writeLookupFormatLocalized(&formatted, result, "table", language, false, theme); err != nil {
				return "", err
			}
			return formatted.String(), nil
		},
		APIRequest: func(method, path, body string) (string, error) {
			currentServer, currentToken, _ := session.current()
			return runAPIUIRequest(client, currentServer, method, path, body, currentToken, language)
		},
		CommandRequest: func(command, input string) (string, error) {
			path, err := session.projectCommandPath(command, input, language)
			if err != nil {
				return "", err
			}
			currentServer, currentToken, _ := session.current()
			return runAPIUIRequest(client, currentServer, http.MethodGet, path, "", currentToken, language)
		},
		TestConnection: func(candidateServer, candidateToken string) error {
			if !isValidServerURL(candidateServer) {
				return errors.New(i18n.T(language, "client.setup.invalid_server", nil))
			}
			discovery, err := discoverAPIVersion(client, candidateServer, language)
			if err != nil {
				return localizedClientFailure(language, "server_test_failed", err)
			}
			candidateToken = strings.TrimSpace(candidateToken)
			if candidateToken != "" {
				if err := validateAPIToken(client, candidateServer, discovery.Data.API.CurrentVersion, candidateToken, language); err != nil {
					return localizeSetupCheckError(err, language)
				}
			}
			session.mu.Lock()
			session.testedServer, session.testedToken, session.testedAPI = candidateServer, candidateToken, discovery.Data.API.CurrentVersion
			session.mu.Unlock()
			return nil
		},
		Connect: func(connection clientgui.Connection) error {
			candidateToken := strings.TrimSpace(connection.Token)
			if connection.StartOnLogin && !connection.SaveConfig {
				return errors.New(i18n.T(language, "client.messages.autostart_requires_config_save", nil))
			}
			session.mu.Lock()
			defer session.mu.Unlock()
			if session.testedServer != strings.TrimSpace(connection.ServerURL) || session.testedToken != candidateToken || session.testedAPI == "" {
				return errors.New(i18n.T(language, "client.messages.test_server_before_connect", nil))
			}
			session.server, session.token, session.apiVersion = session.testedServer, session.testedToken, session.testedAPI
			return nil
		},
		SaveConnection: func(connection clientgui.Connection) error {
			return saveGUIConnection(cfg, configPath, language, connection)
		},
	})
	return localizeGUIRuntimeError(err, language)
}

func saveGUIConnection(cfg *cliConfig, configPath, language string, connection clientgui.Connection) error {
	var startupErr error
	if !connection.StartOnLogin {
		startupErr = setStartAtLogin(false)
	}
	if connection.SaveConfig {
		cfg.Server.Primary = strings.TrimSpace(connection.ServerURL)
		cfg.Auth.Token = strings.TrimSpace(connection.Token)
		if err := saveConfig(cfg, configPath); err != nil {
			return localizedClientFailure(language, "config_save_failed", err)
		}
		if connection.SetAsDefault {
			if err := saveDefaultCLIConnection(connection.ServerURL, connection.Token, configPath); err != nil {
				return localizedClientFailure(language, "default_server_save_failed", err)
			}
		}
	}
	if connection.StartOnLogin {
		startupErr = setStartAtLogin(true)
	}
	if startupErr != nil {
		return startOnLoginError{
			message: i18n.T(language, "client.messages.login_startup_update_failed", map[string]any{
				"error": clientCauseMessage(language, startupErr),
			}),
			cause: startupErr,
		}
	}
	return nil
}

func saveSetupConnection(cfg *cliConfig, configPath, server, token string, setAsDefault bool) error {
	cfg.Server.Primary = strings.TrimSpace(server)
	cfg.Auth.Token = strings.TrimSpace(token)
	if err := saveConfig(cfg, configPath); err != nil {
		return err
	}
	if setAsDefault {
		return saveDefaultCLIConnection(server, token, configPath)
	}
	return nil
}

func saveDefaultCLIConnection(server, token, currentConfigPath string) error {
	root, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	defaultPath := filepath.Join(root, internalOrg, projectName, "cli.yml")
	if filepath.Clean(defaultPath) == filepath.Clean(currentConfigPath) {
		return nil
	}
	defaultConfig, resolvedPath, err := loadConfigFor("")
	if err != nil {
		return err
	}
	defaultConfig.Server.Primary = strings.TrimSpace(server)
	defaultConfig.Auth.Token = strings.TrimSpace(token)
	return saveConfig(defaultConfig, resolvedPath)
}

func runTUI(client *http.Client, server, apiVersion string, input io.Reader, output io.Writer, theme string) error {
	return runTUIWithToken(client, server, apiVersion, input, output, theme, "")
}

func runTUIWithToken(client *http.Client, server, apiVersion string, input io.Reader, output io.Writer, theme, token string, preferences ...clientPreferences) error {
	return runTUIWithWriters(client, server, apiVersion, input, output, os.Stderr, theme, token, preferences...)
}

func runTUIWithWriters(client *http.Client, server, apiVersion string, input io.Reader, output, errorOutput io.Writer, theme, token string, preferences ...clientPreferences) error {
	preference := clientPreferences{language: "en", colorMode: "auto", mouse: true, unicode: true}
	if len(preferences) > 0 {
		preference = preferences[0]
	}
	environment := display.DetectDisplayEnv()
	if terminal, ok := output.(*os.File); ok && terminal == os.Stdout && environment.IsTerminal && !environment.IsDumbTerminal() {
		err := clienttui.Run(input, output, theme, func(code string) (string, error) {
			result, err := lookupZipWithToken(client, server, apiVersion, code, token, preference.language)
			if err != nil {
				return "", err
			}
			var formatted strings.Builder
			colorEnabled, _ := resolveColorEnabled(preference.colorMode, output, preference.language)
			if err := writeLookupFormatLocalized(&formatted, result, "table", preference.language, colorEnabled, theme); err != nil {
				return "", err
			}
			return formatted.String(), nil
		}, clienttui.Options{
			Language:          preference.language,
			ColorMode:         preference.colorMode,
			BannerTitle:       preference.bannerTitle,
			BannerFancyTitle:  preference.bannerFancyTitle,
			BannerServer:      preference.bannerServer,
			BannerFancyServer: preference.bannerFancyServer,
			BannerEmojis:      preference.bannerEmojis,
			Mouse:             preference.mouse,
			Unicode:           preference.unicode,
			APIRequest: func(method, path, body string) (string, error) {
				return runAPIUIRequest(client, server, method, path, body, token, preference.language)
			},
			CommandRequest: func(command, input string) (string, error) {
				path, err := zipCommandPath(append([]string{command}, strings.Fields(input)...), apiVersion, preference.language)
				if err != nil {
					return "", err
				}
				return runAPIUIRequest(client, server, http.MethodGet, path, "", token, preference.language)
			},
		})
		return localizeTUIRuntimeError(err, preference.language)
	}
	return runLineTUIWithWriters(client, server, apiVersion, input, output, errorOutput, theme, token, preference)
}

func runAPIUIRequest(client *http.Client, server, method, endpointPath, body, token string, languages ...string) (string, error) {
	var response strings.Builder
	err := runAPICommand(client, server, method, endpointPath, body, token, &response, languages...)
	if err == nil {
		return response.String(), nil
	}
	var envelope struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(response.String()), &envelope) == nil && strings.TrimSpace(envelope.Message) != "" {
		return "", errors.New(envelope.Message)
	}
	return "", err
}

type clientPreferences struct {
	language          string
	colorMode         string
	mouse             bool
	unicode           bool
	bannerTitle       string
	bannerFancyTitle  string
	bannerServer      string
	bannerFancyServer string
	bannerEmojis      bool
}

func runLineTUIWithToken(client *http.Client, server, apiVersion string, input io.Reader, output io.Writer, theme, token string, preferences ...clientPreferences) error {
	return runLineTUIWithWriters(client, server, apiVersion, input, output, os.Stderr, theme, token, preferences...)
}

func runLineTUIWithWriters(client *http.Client, server, apiVersion string, input io.Reader, output, errorOutput io.Writer, theme, token string, preferences ...clientPreferences) error {
	scanner := bufio.NewScanner(input)
	preference := clientPreferences{language: "en", colorMode: "auto", mouse: true, unicode: true}
	if len(preferences) > 0 {
		preference = preferences[0]
	}
	color, _ := resolveColorEnabled(preference.colorMode, output, preference.language)
	palette := themepkg.GetTerminalPalette(theme)
	prompt := i18n.T(preference.language, "client.messages.line_tui_prompt", map[string]any{
		"label": i18n.T(preference.language, "zipcodes.zip_code", nil),
	})
	for {
		currentPrompt := prompt
		if color {
			currentPrompt = outpututil.ANSIColor(palette.Primary, currentPrompt)
		}
		if _, err := io.WriteString(output, currentPrompt); err != nil {
			return localizedOutputFailure(preference.language, err)
		}
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return localizedClientFailure(preference.language, "input_read_failed", err)
			}
			return nil
		}
		code := strings.TrimSpace(scanner.Text())
		if strings.EqualFold(code, "q") || strings.EqualFold(code, "quit") || strings.EqualFold(code, "exit") {
			return nil
		}
		if !zipPattern.MatchString(code) {
			if _, err := io.WriteString(output, i18n.T(preference.language, "zipcodes.invalid_zip", nil)+"\n"); err != nil {
				return localizedOutputFailure(preference.language, err)
			}
			continue
		}
		result, err := lookupZipWithToken(client, server, apiVersion, code, token, preference.language)
		if err != nil {
			if _, writeErr := fmt.Fprintf(errorOutput, "%s: %v\n", i18n.T(preference.language, "common.error", nil), err); writeErr != nil {
				return localizedOutputFailure(preference.language, writeErr)
			}
			continue
		}
		if err := writeLookupFormatLocalized(output, result, "table", preference.language, color, theme); err != nil {
			return err
		}
	}
}

func lookupZipWithToken(client *http.Client, server, apiVersion, code, token string, languages ...string) (lookupResponse, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	endpoint := strings.TrimRight(server, "/") + "/api/" + apiVersion + "/zipcodes/" + code
	request, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return lookupResponse{}, withCLIExitCode(69, localizedClientFailure(language, "api_request_build_failed", err))
	}
	request.Header.Set("Accept", "application/json")
	setClientLanguage(request, languages...)
	request.Header.Set("User-Agent", projectName+"-cli/"+displayVersion(Version, CommitID))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return lookupResponse{}, withCLIExitCode(69, errors.New(i18n.T(language, "client.messages.api_request_failed", nil)))
	}
	defer func() { _ = response.Body.Close() }()
	var body lookupResponse
	if response.StatusCode != http.StatusOK {
		_ = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body)
		return lookupResponse{}, cliHTTPError(response.StatusCode, body.Error.Message, language)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body); err != nil {
		return lookupResponse{}, withCLIExitCode(65, errors.New(i18n.T(language, "client.messages.decode_server_response_failed", nil)))
	}
	if !body.Success {
		return lookupResponse{}, withCLIExitCode(65, errors.New(i18n.T(language, "client.messages.lookup_failed", nil)))
	}
	return body, nil
}

func writeLookupFormat(output io.Writer, body lookupResponse, format string) error {
	return writeLookupFormatLocalized(output, body, format, "en", false, "dark")
}

func writeLookupFormatLocalized(output io.Writer, body lookupResponse, format, language string, color bool, theme string) error {
	palette := themepkg.GetTerminalPalette(theme)
	label := func(key, fallback string) string {
		value := i18n.T(language, key, nil)
		if value == key || value == "" {
			return fallback
		}
		return value
	}
	field := func(key, fallback, value string) string {
		name := label(key, fallback)
		if color {
			name = outpututil.ANSIColor(palette.Primary, name)
		}
		return name + ": " + value + "\n"
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return withCLIExitCode(74, localizedOutputFailure(language, encoder.Encode(body.Data)))
	case "plain":
		state := body.Data.State
		if body.Data.StateFull != "" {
			state += " (" + body.Data.StateFull + ")"
		}
		if _, err := fmt.Fprintf(output, "%s, %s (%s)\n", body.Data.City, state, body.Data.Zip); err != nil {
			return withCLIExitCode(74, localizedOutputFailure(language, err))
		}
		_, err := io.WriteString(output, field("zipcodes.county", "County", body.Data.County)+field("zipcodes.latitude", "Latitude", fmt.Sprint(body.Data.Latitude))+field("zipcodes.longitude", "Longitude", fmt.Sprint(body.Data.Longitude))+field("zipcodes.timezone", "Time zone", body.Data.Timezone)+field("zipcodes.area_codes", "Area codes", strings.Join(body.Data.AreaCodes, ", ")))
		return withCLIExitCode(74, localizedOutputFailure(language, err))
	case "table":
		state := body.Data.State
		if body.Data.StateFull != "" {
			state += " (" + body.Data.StateFull + ")"
		}
		_, err := io.WriteString(output, field("zipcodes.zip_code", "ZIP", body.Data.Zip)+field("zipcodes.city", "City", body.Data.City)+field("zipcodes.state", "State", state)+field("zipcodes.county", "County", body.Data.County)+field("zipcodes.latitude", "Latitude", fmt.Sprint(body.Data.Latitude))+field("zipcodes.longitude", "Longitude", fmt.Sprint(body.Data.Longitude))+field("zipcodes.timezone", "Time zone", body.Data.Timezone)+field("zipcodes.area_codes", "Area codes", strings.Join(body.Data.AreaCodes, ", ")))
		return withCLIExitCode(74, localizedOutputFailure(language, err))
	default:
		return withCLIExitCode(2, errors.New(i18n.T(language, "client.messages.invalid_output_format", map[string]any{"format": format})))
	}
}

func displayVersion(version, commit string) string {
	if version != "devel" && version != "" {
		return version
	}
	if regexp.MustCompile(`^[[:xdigit:]]{7,}$`).MatchString(commit) {
		return commit[:7]
	}
	return "devel"
}

func formatClientDebugStatus(language, name, mode, server, apiVersion string) string {
	return i18n.T(language, "client.messages.debug_status", map[string]any{
		"client":      name,
		"mode":        mode,
		"server":      server,
		"api_version": apiVersion,
	})
}

func discoverAPIVersion(client *http.Client, server string, languages ...string) (discoveryResponse, error) {
	return discoverAPIVersionWithToken(client, server, "", languages...)
}

func discoverAPIVersionWithToken(client *http.Client, server, token string, languages ...string) (discoveryResponse, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	request, err := http.NewRequest(http.MethodGet, strings.TrimRight(server, "/")+"/api/autodiscover", nil)
	if err != nil {
		return discoveryResponse{}, withCLIExitCode(69, localizedClientFailure(language, "api_request_build_failed", err))
	}
	request.Header.Set("Accept", "application/json")
	setClientLanguage(request, languages...)
	request.Header.Set("User-Agent", projectName+"-cli/"+displayVersion(Version, CommitID))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return discoveryResponse{}, errors.New(i18n.T(language, "client.messages.api_request_failed", nil))
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return discoveryResponse{}, cliHTTPError(response.StatusCode, "", language)
	}
	var discovery discoveryResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&discovery); err != nil {
		return discoveryResponse{}, errors.New(i18n.T(language, "client.messages.decode_server_response_failed", nil))
	}
	apiVersion := discovery.Data.API.CurrentVersion
	if !discovery.OK || !regexp.MustCompile(`^v[1-9][0-9]*$`).MatchString(apiVersion) {
		return discoveryResponse{}, errors.New(i18n.T(language, "client.messages.invalid_api_version", nil))
	}
	return discovery, nil
}

var (
	errInvalidClientArguments = errors.New("invalid client command-line arguments")
	errInvalidAPIToken        = errors.New("API token is invalid or expired")
	errEmptyTokenFile         = errors.New("token file is empty")
)

type clientFlagParseError struct {
	message string
	cause   error
}

func (err clientFlagParseError) Error() string { return err.message }
func (err clientFlagParseError) Unwrap() error { return err.cause }
func (err clientFlagParseError) Is(target error) bool {
	return target == errInvalidClientArguments
}

func validateAPIToken(client *http.Client, server, apiVersion, token string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	endpoint := strings.TrimRight(server, "/") + "/api/" + apiVersion + "/server/auth/check"
	request, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return withCLIExitCode(69, localizedClientFailure(language, "api_request_build_failed", err))
	}
	request.Header.Set("Accept", "application/json")
	setClientLanguage(request, languages...)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("User-Agent", projectName+"-cli/"+displayVersion(Version, CommitID))
	response, err := client.Do(request)
	if err != nil {
		return withCLIExitCode(69, localizedClientError{
			message: i18n.T(language, "client.messages.api_request_failed", nil),
			cause:   err,
		})
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusUnauthorized {
			return withCLIExitCode(77, errInvalidAPIToken)
		}
		return cliHTTPError(response.StatusCode, "", language)
	}
	return nil
}

func setClientLanguage(request *http.Request, languages ...string) {
	language := "en"
	if len(languages) > 0 && i18n.IsSupported(languages[0]) {
		language = strings.TrimSpace(languages[0])
	}
	request.Header.Set("Accept-Language", language)
}

func compareVersions(left, right string) int {
	leftVersion, leftOK := parseCLIVersion(left)
	rightVersion, rightOK := parseCLIVersion(right)
	if !leftOK {
		return -1
	}
	if !rightOK || leftVersion.format != rightVersion.format {
		return 0
	}
	if leftVersion.format == cliVersionDevel {
		if leftVersion.value == rightVersion.value {
			return 0
		}
		return -1
	}
	return compareParsedCLIVersions(leftVersion, rightVersion)
}

func compareParsedCLIVersions(left, right parsedCLIVersion) int {
	if left.format == cliVersionTimestampBeta {
		return strings.Compare(left.value, right.value)
	}
	for _, pair := range [][2]int{{left.major, right.major}, {left.minor, right.minor}, {left.patch, right.patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

func loadConfig() (*cliConfig, string, error) {
	return loadConfigFor("")
}

func defaultCLIConfig() *cliConfig {
	cfg := &cliConfig{Defaults: map[string]any{"lang": "auto", "limit": defaultSearchLimit}}
	cfg.App.SpecVersion = specversion.RecordedVersion(time.Now())
	cfg.Server.APIVersion = "v1"
	cfg.Server.Timeout = "30s"
	cfg.Server.Retry = 3
	cfg.Server.RetryDelay = "1s"
	cfg.Display.Mode = "auto"
	cfg.Output.Format = "table"
	cfg.Output.Color = "auto"
	cfg.Output.Pager = "auto"
	cfg.TUI.Enabled = true
	cfg.TUI.Theme = "dark"
	cfg.TUI.Mouse = true
	cfg.TUI.Unicode = true
	cfg.Logging.Level = "warn"
	cfg.Logging.Rotate = "weekly,50MB"
	cfg.Logging.Keep = "none"
	cfg.Cache.Enabled = true
	cfg.Cache.TTL = "5m"
	cfg.Cache.MaxSize = "100MB"
	return cfg
}

func configuredClientLanguage(cfg *cliConfig) string {
	if cfg == nil {
		return "auto"
	}
	value, ok := cfg.Defaults["lang"]
	if !ok {
		return "auto"
	}
	language, ok := value.(string)
	if !ok || strings.TrimSpace(language) == "" {
		return "auto"
	}
	return strings.TrimSpace(language)
}

func configuredSearchLimit(value any) (int, error) {
	if value == nil {
		return defaultSearchLimit, nil
	}
	limit, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(value)))
	if err != nil || limit < 1 || limit > 250 {
		return 0, errors.New("defaults.limit must be an integer from 1 to 250")
	}
	return limit, nil
}

func localizedServerSettingsFailure(language string, cause error) error {
	return localizedClientError{
		message: i18n.T(language, "client.messages.invalid_server_settings", nil),
		cause:   cause,
	}
}

// newHTTPClient applies the configured per-request timeout.
func newHTTPClient(cfg *cliConfig, languages ...string) (*http.Client, *requestTrace, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	timeout, err := time.ParseDuration(cfg.Server.Timeout)
	if err != nil || timeout <= 0 {
		return nil, nil, errors.New(i18n.T(language, "client.messages.invalid_server_timeout", nil))
	}
	if cfg.Server.Retry < 0 || cfg.Server.Retry > 10 {
		return nil, nil, errors.New(i18n.T(language, "client.messages.invalid_server_retry", nil))
	}
	delay, err := time.ParseDuration(cfg.Server.RetryDelay)
	if err != nil || delay < 0 {
		return nil, nil, errors.New(i18n.T(language, "client.messages.invalid_server_retry_delay", nil))
	}
	var next http.RoundTripper = retryRoundTripper{next: http.DefaultTransport, retries: cfg.Server.Retry, delay: delay, language: language}
	if cfg.Cache.Enabled {
		ttl, err := time.ParseDuration(cfg.Cache.TTL)
		if err != nil || ttl <= 0 {
			return nil, nil, errors.New(i18n.T(language, "client.messages.invalid_cache_ttl", nil))
		}
		maxBytes, err := parseCacheLimit(cfg.Cache.MaxSize, language)
		if err != nil {
			return nil, nil, err
		}
		cacheRoot, err := os.UserCacheDir()
		if err != nil {
			return nil, nil, localizedClientError{
				message: i18n.T(language, "client.messages.system_error", nil),
				cause:   err,
			}
		}
		next = &responseCacheTransport{
			next: next, directory: filepath.Join(cacheRoot, internalOrg, projectName, "cache"),
			ttl: ttl, maxBytes: maxBytes,
		}
	}
	trace := &requestTrace{}
	next = requestTraceRoundTripper{next: next, trace: trace}
	return &http.Client{
		Timeout:   timeout,
		Transport: next,
	}, trace, nil
}

type retryRoundTripper struct {
	next     http.RoundTripper
	retries  int
	delay    time.Duration
	language string
}

func (transport retryRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	client := transport.next
	if client == nil {
		client = http.DefaultTransport
	}
	for attempt := 0; ; attempt++ {
		current := request
		if attempt > 0 {
			current = request.Clone(request.Context())
			if request.Body != nil {
				if request.GetBody == nil {
					return nil, errors.New(i18n.T(transport.language, "client.messages.request_body_not_replayable", nil))
				}
				body, err := request.GetBody()
				if err != nil {
					return nil, err
				}
				current.Body = body
			}
		}
		response, err := client.RoundTrip(current)
		if attempt >= transport.retries || err == nil && !retryableStatus(response.StatusCode) {
			return response, err
		}
		if response != nil {
			_ = response.Body.Close()
		}
		if attempt < transport.retries && transport.delay > 0 {
			wait := 30 * time.Second
			if transport.delay <= wait/(1<<attempt) {
				wait = transport.delay * (1 << attempt)
			}
			timer := time.NewTimer(wait)
			select {
			case <-request.Context().Done():
				timer.Stop()
				return nil, request.Context().Err()
			case <-timer.C:
			}
		}
		if err != nil && request.Context().Err() != nil {
			return nil, err
		}
	}
}

func retryableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// ensureClientDirectories prepares the invoking user's client state paths.
func ensureClientDirectories() error {
	configRoot, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	profile := filepath.Join(internalOrg, projectName)
	directories := []string{
		filepath.Join(configRoot, profile),
		filepath.Join(cacheRoot, profile, "cache"),
	}
	if runtime.GOOS == "windows" {
		directories = append(directories,
			filepath.Join(cacheRoot, profile, "data"),
			filepath.Join(cacheRoot, profile, "log"),
		)
	} else {
		directories = append(directories,
			filepath.Join(home, ".local", "share", profile),
			filepath.Join(home, ".local", "log", profile),
		)
	}
	for _, directory := range directories {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", directory, err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(directory, 0o700); err != nil {
				return fmt.Errorf("secure %s: %w", directory, err)
			}
		}
	}
	return nil
}

func loadConfigFor(configName string, languages ...string) (*cliConfig, string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, "", err
	}
	configDir := filepath.Join(root, internalOrg, projectName)
	path, err := resolveConfigPath(configName, configDir)
	if err != nil {
		return nil, "", err
	}
	config.CleanUnknownConfigFile(path, cliConfig{})
	cfg := defaultCLIConfig()
	data, err := os.ReadFile(path)
	if err == nil {
		var values map[string]any
		if err := yaml.Unmarshal(data, &values); err != nil {
			return nil, "", err
		}
		values = config.NormalizeBooleanValuesWithSources(values, cliConfig{}, defaultCLIConfig(), []string{path})
		normalized, err := yaml.Marshal(values)
		if err != nil {
			return nil, "", err
		}
		if err := yaml.Unmarshal(normalized, cfg); err != nil {
			return nil, "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	} else if configName != "" {
		if filepath.Ext(configName) == ".yml" || filepath.Ext(configName) == ".yaml" {
			return nil, "", errors.New(i18n.T(firstLanguage(languages), "client.messages.config_path_missing", map[string]any{"path": path}))
		}
		if _, statErr := os.Stat(path); statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) {
				return nil, "", statErr
			}
		}
	}
	return cfg, path, nil
}

func resolveConfigPath(configName, configDir string) (string, error) {
	if strings.TrimSpace(configName) == "" {
		return filepath.Join(configDir, "cli.yml"), nil
	}
	name := strings.TrimSpace(configName)
	if strings.HasPrefix(name, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		name = filepath.Join(home, name[2:])
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(configDir, name)
	}
	extension := filepath.Ext(name)
	if extension == ".yml" || extension == ".yaml" || extension != "" {
		return name, nil
	}
	if _, err := os.Stat(name + ".yml"); err == nil {
		return name + ".yml", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(name + ".yaml"); err == nil {
		return name + ".yaml", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return name + ".yml", nil
}

func readTokenFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errEmptyTokenFile
	}
	return token, nil
}

func saveConfig(cfg *cliConfig, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		return errors.Join(err, file.Close())
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close())
	}
	return file.Close()
}
