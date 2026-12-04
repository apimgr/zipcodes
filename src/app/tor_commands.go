package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/overlay"
)

func handleTorMaintenance(args []string, configDir, dataDir, portOverride string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(args) == 0 {
		return torCommandError(language, "tor_usage", nil)
	}
	operation := args[0]
	endpoint, method, body, err := torMaintenanceRequest(operation, args[1:], language)
	if err != nil {
		return err
	}
	cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.tor_config_load_failed", nil))
	}
	port := strings.TrimSpace(portOverride)
	if port == "" {
		port = strings.TrimSpace(os.Getenv("PORT"))
	}
	if port == "" {
		port = strings.TrimSpace(cfg.Server.Port)
	}
	if port != "" {
		if _, parsed, err := net.SplitHostPort(port); err == nil {
			port = parsed
		}
	}
	if port != "" {
		request, err := http.NewRequestWithContext(context.Background(), method, "http://127.0.0.1:"+port+endpoint, strings.NewReader(string(body)))
		if err == nil {
			request.Header.Set("Accept-Language", language)
			if method == http.MethodPost {
				request.Header.Set("Content-Type", "application/json")
			}
			client := &http.Client{Timeout: torControlRequestTimeout(endpoint, cfg.Server.Tor)}
			response, requestErr := client.Do(request)
			if requestErr == nil {
				defer func() { _ = response.Body.Close() }()
				var envelope struct {
					OK      bool            `json:"ok"`
					Data    json.RawMessage `json:"data"`
					Message string          `json:"message"`
				}
				if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
					return errors.New(i18n.T(language, "cli.tor_response_decode_failed", nil))
				}
				if response.StatusCode < 200 || response.StatusCode >= 300 || !envelope.OK {
					if envelope.Message == "" {
						envelope.Message = i18n.T(language, "cli.tor_control_failed", nil)
					}
					return errors.New(envelope.Message)
				}
				var output any
				if err := json.Unmarshal(envelope.Data, &output); err != nil {
					return errors.New(i18n.T(language, "cli.tor_data_decode_failed", nil))
				}
				return printTorJSON(output)
			}
		}
		if operation != "status" && operation != "validate" {
			return torCommandError(language, "tor_no_server", nil)
		}
	}
	if operation != "status" && operation != "validate" {
		return torCommandError(language, "tor_no_server", nil)
	}
	return torDiskStatus(operation, cfg.Server.Tor, configDir, dataDir, language)
}

func torControlRequestTimeout(endpoint string, cfg config.TorConfig) time.Duration {
	if endpoint != "/server/tor/restart" && endpoint != "/server/tor/regenerate" && endpoint != "/server/tor/vanity/apply" && endpoint != "/server/tor/import-keys" {
		return 5 * time.Second
	}
	startup := cfg.StartupTimeout
	if startup < 10 || startup > 300 {
		startup = 60
	}
	bootstrap := cfg.BootstrapTimeout
	if bootstrap < 30 || bootstrap > 600 {
		bootstrap = 120
	}
	return time.Duration(startup+bootstrap+30) * time.Second
}

func HandleTorMaintenance(args []string, configDir, dataDir, portOverride string, languages ...string) error {
	return handleTorMaintenance(args, configDir, dataDir, portOverride, languages...)
}

func torCommandError(language, key string, values map[string]any) error {
	return errors.New(i18n.T(language, "cli."+key, values))
}

func torMaintenanceRequest(operation string, args []string, languages ...string) (string, string, []byte, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if operation == "vanity" {
		if len(args) == 0 {
			return "", "", nil, torCommandError(language, "tor_usage", nil)
		}
		switch args[0] {
		case "stop":
			if len(args) != 1 {
				return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
			}
			return "/server/tor/vanity/stop", http.MethodPost, []byte("{}"), nil
		case "apply":
			if len(args) > 3 {
				return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
			}
			address := ""
			confirmArgs := args[1:]
			if len(confirmArgs) > 0 && confirmArgs[0] != "--yes" {
				address = confirmArgs[0]
				confirmArgs = confirmArgs[1:]
			}
			confirmed, err := confirmTorOperation("cli.tor_action_apply_vanity", confirmArgs, language)
			if err != nil {
				return "", "", nil, err
			}
			if !confirmed {
				return "", "", nil, torCommandError(language, "tor_operation_cancelled", nil)
			}
			request, err := json.Marshal(map[string]any{"address": address, "confirm": true})
			return "/server/tor/vanity/apply", http.MethodPost, request, err
		case "start":
			prefix := ""
			workers := 0
			for index := 1; index < len(args); index++ {
				switch args[index] {
				case "--prefix":
					index++
					if index >= len(args) {
						return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
					}
					prefix = args[index]
				case "--workers":
					index++
					if index >= len(args) {
						return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
					}
					parsed, err := strconv.Atoi(args[index])
					if err != nil {
						return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
					}
					workers = parsed
				default:
					return "", "", nil, torCommandError(language, "tor_unknown_argument", map[string]any{"argument": args[index]})
				}
			}
			if _, err := overlay.ValidateVanitySearch(prefix, workers); err != nil {
				return "", "", nil, torCommandError(language, "tor_vanity_invalid", nil)
			}
			request, err := json.Marshal(map[string]any{"prefix": prefix, "workers": workers})
			return "/server/tor/vanity/start", http.MethodPost, request, err
		default:
			return "", "", nil, torCommandError(language, "tor_usage", nil)
		}
	}
	switch operation {
	case "status":
		if len(args) != 0 {
			return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
		}
		return "/server/tor/status", http.MethodGet, nil, nil
	case "validate":
		if len(args) != 0 {
			return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
		}
		return "/server/tor/validate", http.MethodPost, []byte("{}"), nil
	case "restart":
		if len(args) != 0 {
			return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
		}
		return "/server/tor/restart", http.MethodPost, []byte("{}"), nil
	case "regenerate":
		confirmed, err := confirmTorOperation("cli.tor_action_regenerate", args, language)
		if err != nil {
			return "", "", nil, err
		}
		if !confirmed {
			return "", "", nil, torCommandError(language, "tor_operation_cancelled", nil)
		}
		return "/server/tor/regenerate", http.MethodPost, []byte(`{"confirm":true}`), nil
	case "import-keys":
		if len(args) < 1 {
			return "", "", nil, torCommandError(language, "tor_invalid_arguments", nil)
		}
		path := args[0]
		if !filepath.IsAbs(path) {
			return "", "", nil, torCommandError(language, "tor_path_must_be_absolute", nil)
		}
		confirmed, err := confirmTorOperation("cli.tor_action_import", args[1:], language)
		if err != nil {
			return "", "", nil, err
		}
		if !confirmed {
			return "", "", nil, torCommandError(language, "tor_operation_cancelled", nil)
		}
		request, err := json.Marshal(map[string]any{"path": path, "confirm": true})
		return "/server/tor/import-keys", http.MethodPost, request, err
	case "vanity-apply":
		address := ""
		if len(args) > 0 {
			address = args[0]
		}
		confirmed, err := confirmTorOperation("cli.tor_action_apply_vanity", args[1:], language)
		if err != nil {
			return "", "", nil, err
		}
		if !confirmed {
			return "", "", nil, torCommandError(language, "tor_operation_cancelled", nil)
		}
		request, err := json.Marshal(map[string]any{"address": address, "confirm": true})
		return "/server/tor/vanity/apply", http.MethodPost, request, err
	default:
		return "", "", nil, torCommandError(language, "tor_unknown_operation", map[string]any{"operation": operation})
	}
}

func confirmTorOperation(actionKey string, args []string, languages ...string) (bool, error) {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	yes := false
	for _, arg := range args {
		if arg == "--yes" {
			yes = true
		} else {
			return false, torCommandError(language, "tor_unknown_argument", map[string]any{"argument": arg})
		}
	}
	if yes {
		return true, nil
	}
	action := i18n.T(language, actionKey, nil)
	if _, err := fmt.Fprint(os.Stdout, i18n.T(language, "cli.tor_confirm_prompt", map[string]any{"action": action})); err != nil {
		return false, fmt.Errorf("write confirmation prompt: %w", err)
	}
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, os.ErrClosed) {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	return config.IsTruthy(answer), nil
}

func torDiskStatus(operation string, cfg config.TorConfig, configDir, dataDir string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if operation == "validate" {
		checked := overlay.TorConfig{
			Binary: cfg.Binary, StartupTimeout: cfg.StartupTimeout, BootstrapTimeout: cfg.BootstrapTimeout,
			UseNetwork: cfg.UseNetwork, MaxCircuits: cfg.MaxCircuits, CircuitTimeout: cfg.CircuitTimeout,
			SafeLogging: cfg.SafeLogging, MaxStreamsPerCircuit: cfg.MaxStreamsPerCircuit,
			CloseCircuitOnStreamLimit: cfg.CloseCircuitOnStreamLimit, BandwidthRate: cfg.BandwidthRate,
			BandwidthBurst: cfg.BandwidthBurst, MaxMonthlyBandwidth: cfg.MaxMonthlyBandwidth,
			NumIntroPoints: cfg.NumIntroPoints, VirtualPort: cfg.VirtualPort,
		}
		issues := make([]map[string]string, 0)
		if err := overlay.ValidateTorConfig(checked); err != nil {
			issues = append(issues, map[string]string{"field": "server.tor", "message": i18n.T(language, "cli.tor_config_invalid", nil)})
		}
		if _, err := os.Stat(filepath.Join(configDir, "tor", "torrc")); err != nil {
			issues = append(issues, map[string]string{"field": "torrc", "message": i18n.T(language, "cli.tor_config_missing", nil)})
		}
		return printTorJSON(map[string]any{"valid": len(issues) == 0, "errors": issues})
	}
	status := map[string]any{"running": false, "version": "", "bootstrap_percent": 0, "circuit_established": false}
	hostnamePath := filepath.Join(dataDir, "tor", "site", "hostname")
	if data, err := os.ReadFile(hostnamePath); err == nil {
		if address := strings.TrimSpace(string(data)); strings.HasSuffix(address, ".onion") {
			status["onion_address"] = address
		}
	}
	return printTorJSON(status)
}

func printTorJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
