package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
	"golang.org/x/term"
)

type requestTrace struct {
	mu        sync.Mutex
	started   time.Time
	server    string
	requestID string
}

type requestTraceRoundTripper struct {
	next  http.RoundTripper
	trace *requestTrace
}

var activeClientLogger struct {
	sync.RWMutex
	manager *logging.Manager
	level   string
}

func setActiveClientLogger(manager *logging.Manager, level string) {
	activeClientLogger.Lock()
	activeClientLogger.manager = manager
	activeClientLogger.level = strings.ToLower(strings.TrimSpace(level))
	activeClientLogger.Unlock()
}

func writeClientLog(level, format string, args ...any) {
	activeClientLogger.RLock()
	manager, configuredLevel := activeClientLogger.manager, activeClientLogger.level
	activeClientLogger.RUnlock()
	if manager == nil || !clientLogLevelEnabled(level, configuredLevel) {
		return
	}
	_ = manager.WriteEvent("server", strings.ToUpper(level)+" "+format, args...)
}

func writeClientAudit(event string, fields map[string]string) error {
	activeClientLogger.RLock()
	manager := activeClientLogger.manager
	activeClientLogger.RUnlock()
	if manager == nil {
		return logging.ErrAuditUnavailable
	}
	details := make(map[string]any, len(fields))
	for key, value := range fields {
		details[key] = value
	}
	success := event != "cli.update_checksum_invalid" && event != "cli.update_forced"
	return manager.WriteAudit(logging.AuditEvent{
		Event: event, Category: "server", Severity: "info", ActorType: "system",
		Details: details, Source: "cli", Success: success,
	})
}

func clientLogLevelEnabled(level, configuredLevel string) bool {
	severity := map[string]int{"debug": 0, "info": 1, "warn": 2, "error": 3}
	return severity[strings.ToLower(level)] >= severity[strings.ToLower(configuredLevel)]
}

func (transport requestTraceRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	start := time.Now()
	transport.trace.mu.Lock()
	if transport.trace.started.IsZero() {
		transport.trace.started = start
	}
	transport.trace.server = request.URL.Scheme + "://" + request.URL.Host
	transport.trace.mu.Unlock()
	response, err := transport.next.RoundTrip(request)
	if response != nil {
		transport.trace.mu.Lock()
		transport.trace.requestID = response.Header.Get("X-Request-ID")
		transport.trace.mu.Unlock()
	}
	return response, err
}

func (trace *requestTrace) details() (string, string, time.Duration) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.started.IsZero() {
		return "", "", 0
	}
	return trace.server, trace.requestID, time.Since(trace.started)
}

func writeVerboseDetails(output io.Writer, trace *requestTrace, language string) error {
	server, requestID, elapsed := trace.details()
	if server == "" {
		return nil
	}
	_, err := fmt.Fprintf(output, "%s: %s\n%s: %s\n%s: %s\n",
		i18n.T(language, "client.messages.verbose_server", nil), server,
		i18n.T(language, "client.messages.verbose_request_id", nil), requestID,
		i18n.T(language, "client.messages.verbose_elapsed", nil), elapsed.Round(time.Millisecond))
	return localizedOutputFailure(language, err)
}

func localizedOutputFailure(language string, cause error) error {
	if cause == nil {
		return nil
	}
	return localizedClientError{
		message: i18n.T(language, "client.messages.system_error", nil),
		cause:   cause,
	}
}

func configureClientLogging(cfg *cliConfig, languages ...string) (*logging.Manager, io.Writer, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	level := strings.ToLower(strings.TrimSpace(cfg.Logging.Level))
	switch level {
	case "debug", "info", "warn", "error":
	default:
		return nil, nil, errors.New(i18n.T(language, "client.messages.invalid_logging_level", nil))
	}
	logPath := strings.TrimSpace(cfg.Logging.File)
	if logPath == "" {
		logRoot, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, err
		}
		if runtimeGOOSWindows() {
			localRoot, err := os.UserCacheDir()
			if err != nil {
				return nil, nil, err
			}
			logPath = filepath.Join(localRoot, internalOrg, projectName, "log", "cli.log")
		} else {
			logPath = filepath.Join(logRoot, ".local", "log", internalOrg, projectName, "cli.log")
		}
	} else if !filepath.IsAbs(logPath) {
		logRoot, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, err
		}
		if runtimeGOOSWindows() {
			localRoot, err := os.UserCacheDir()
			if err != nil {
				return nil, nil, err
			}
			logRoot = filepath.Join(localRoot, internalOrg, projectName, "log")
		} else {
			logRoot = filepath.Join(logRoot, ".local", "log", internalOrg, projectName)
		}
		logPath = filepath.Join(logRoot, logPath)
	}
	logPath, err := filepath.Abs(logPath)
	if err != nil {
		return nil, nil, err
	}
	logDir, logName := filepath.Dir(logPath), filepath.Base(logPath)
	manager, err := logging.Configure(logDir, logging.Config{
		Level: level,
		Defaults: logging.FileConfig{
			Rotate: cfg.Logging.Rotate,
			Keep:   cfg.Logging.Keep,
		},
		Files: map[string]logging.FileConfig{
			"server": {Filename: "cli-events.log", Format: "text", Rotate: cfg.Logging.Rotate, Keep: cfg.Logging.Keep, Enabled: true},
			"audit":  {Filename: logName, Format: "json", Rotate: cfg.Logging.Rotate, Keep: cfg.Logging.Keep, Enabled: true, Events: cfg.Logging.Events},
		},
	})
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(logPath, 0o600); err != nil {
		_ = manager.Close()
		return nil, nil, fmt.Errorf("secure CLI log file: %w", err)
	}
	previous := log.Writer()
	log.SetOutput(io.Discard)
	setActiveClientLogger(manager, level)
	return manager, previous, nil
}

func applyClientEnvironment(cfg *cliConfig, languages ...string) error {
	copyString := func(environment string, value *string) {
		if candidate := strings.TrimSpace(os.Getenv(environment)); candidate != "" {
			*value = candidate
		}
	}
	language := resolveClientLanguage("", configuredClientLanguage(cfg))
	if len(languages) > 0 {
		language = resolveClientLanguage(languages[0], configuredClientLanguage(cfg))
	}
	copyString("ZIPCODES_SERVER_TIMEOUT", &cfg.Server.Timeout)
	copyString("ZIPCODES_OUTPUT_FORMAT", &cfg.Output.Format)
	copyString("ZIPCODES_OUTPUT_COLOR", &cfg.Output.Color)
	if candidate := strings.TrimSpace(os.Getenv("ZIPCODES_OUTPUT_EMOJI")); candidate != "" {
		value := config.ParseBoolOrDefault("ZIPCODES_OUTPUT_EMOJI", candidate, cfg.Output.Emoji != nil && *cfg.Output.Emoji)
		cfg.Output.Emoji = &value
	}
	if cfg.Output.Pager != "auto" && cfg.Output.Pager != "always" && cfg.Output.Pager != "never" {
		return errors.New(i18n.T(language, "client.messages.invalid_pager", nil))
	}
	return nil
}

func runtimeGOOSWindows() bool { return os.PathSeparator == '\\' }

func logClientInvocation(language string, err error, trace *requestTrace) {
	if err != nil {
		message := i18n.T(language, "client.messages.log_invocation_failed", map[string]any{"error_type": fmt.Sprintf("%T", err)})
		writeClientLog("error", "%s", message)
		return
	}
	if trace == nil {
		return
	}
	server, requestID, elapsed := trace.details()
	if server != "" {
		message := i18n.T(language, "client.messages.log_request_completed", map[string]any{
			"server": server, "request_id": requestID, "elapsed": elapsed.Round(time.Millisecond),
		})
		writeClientLog("info", "%s", message)
	}
}

func parseCacheLimit(value string, languages ...string) (int64, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	value = strings.ToUpper(strings.TrimSpace(value))
	units := []struct {
		suffix     string
		multiplier int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}}
	for _, unit := range units {
		if strings.HasSuffix(value, unit.suffix) {
			number, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(value, unit.suffix)), 10, 64)
			if err != nil || number <= 0 || number > int64(^uint64(0)>>1)/unit.multiplier {
				return 0, errors.New(i18n.T(language, "client.messages.invalid_cache_size", nil))
			}
			return number * unit.multiplier, nil
		}
	}
	return 0, errors.New(i18n.T(language, "client.messages.invalid_cache_size_units", nil))
}

func writeCLIOutput(output, stderr io.Writer, data []byte, pagerMode string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	return writeCLIOutputWithInput(os.Stdin, output, stderr, data, pagerMode, "plain", language)
}

func writeCLIOutputWithInput(input io.Reader, output, stderr io.Writer, data []byte, pagerMode, outputFormat, language string) error {
	pagerMode = strings.ToLower(strings.TrimSpace(pagerMode))
	if pagerMode != "auto" && pagerMode != "always" && pagerMode != "never" {
		return errors.New(i18n.T(language, "client.messages.invalid_pager", nil))
	}
	outputFile, outputIsFile := output.(*os.File)
	outputIsTerminal := outputIsFile && term.IsTerminal(int(outputFile.Fd()))
	inputFile, inputIsFile := input.(*os.File)
	inputIsTerminal := inputIsFile && term.IsTerminal(int(inputFile.Fd()))
	if !outputIsTerminal || pagerMode == "never" {
		_, err := output.Write(data)
		return localizedOutputFailure(language, err)
	}
	if pagerMode == "auto" {
		_, rows, err := term.GetSize(int(outputFile.Fd()))
		if err != nil || !shouldPageCLIOutput(pagerMode, outputFormat, inputIsTerminal, outputIsTerminal, os.Getenv("TERM"), outputLineCount(data), rows) {
			_, writeErr := output.Write(data)
			return localizedOutputFailure(language, writeErr)
		}
	}
	command, ok := resolvePagerCommand(os.Environ(), exec.LookPath)
	if !ok {
		_, writeErr := output.Write(data)
		return localizedOutputFailure(language, writeErr)
	}
	return runPagerCommand(command, data, output, stderr, language)
}

func shouldPageCLIOutput(mode, outputFormat string, inputTerminal, outputTerminal bool, terminal string, lines, rows int) bool {
	if !outputTerminal || mode == "never" {
		return false
	}
	if mode == "always" {
		return true
	}
	if mode != "auto" || !inputTerminal || strings.EqualFold(strings.TrimSpace(terminal), "dumb") {
		return false
	}
	format := strings.ToLower(strings.TrimSpace(outputFormat))
	if format != "table" && format != "plain" {
		return false
	}
	return rows > 0 && lines > rows
}

func outputLineCount(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	lines := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		lines++
	}
	return lines
}

type pagerCommandLookup func(string) (string, error)

func resolvePagerCommand(environ []string, lookPath pagerCommandLookup) (*exec.Cmd, bool) {
	pager, pagerSet := environmentValue(environ, "PAGER")
	var path string
	var arguments []string
	if pagerSet && strings.TrimSpace(pager) != "" {
		fields := strings.Fields(pager)
		if len(fields) == 0 {
			return nil, false
		}
		var err error
		path, err = lookPath(fields[0])
		if err != nil {
			return nil, false
		}
		arguments = fields[1:]
	} else {
		var err error
		path, err = lookPath("less")
		if err != nil {
			path, err = lookPath("more")
		}
		if err != nil {
			return nil, false
		}
	}
	cmd := exec.Command(path, arguments...)
	cmd.Env = append([]string(nil), environ...)
	if filepath.Base(path) == "less" {
		if _, set := environmentValue(environ, "LESS"); !set {
			cmd.Env = append(cmd.Env, "LESS=FRX")
		}
	}
	return cmd, true
}

func environmentValue(environ []string, name string) (string, bool) {
	prefix := name + "="
	for _, entry := range environ {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix), true
		}
	}
	return "", false
}

func runPagerCommand(command *exec.Cmd, data []byte, output, stderr io.Writer, language string) error {
	command.Stdin = bytes.NewReader(data)
	command.Stdout = output
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		if command.ProcessState == nil {
			_, writeErr := output.Write(data)
			return localizedOutputFailure(language, writeErr)
		}
	}
	return nil
}
