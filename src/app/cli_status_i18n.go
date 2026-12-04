package app

import "github.com/apimgr/zipcodes/src/common/i18n"

func localizedCLIHealthStatus(language, status string) string {
	keys := map[string]string{
		"healthy":          "cli.status_healthy",
		"degraded":         "cli.status_degraded",
		"unhealthy":        "cli.status_unhealthy",
		"maintenance":      "cli.status_maintenance",
		"shutting_down":    "cli.status_shutting_down",
		"restart_required": "cli.status_restart_required_value",
	}
	if key, ok := keys[status]; ok {
		return i18n.T(language, key, nil)
	}
	return status
}

func localizedCLII2PStatus(language, state, status, provider string) string {
	key := "cli.status_i2p_unknown"
	values := map[string]any{"provider": provider}
	switch state {
	case "running":
		key = "cli.status_i2p_running"
		if provider != "" && provider != "none" {
			key = "cli.status_i2p_running_provider"
		}
	case "no_provider":
		key = "cli.status_i2p_no_provider"
	case "starting", "building":
		key = "cli.status_i2p_starting"
	case "error":
		key = "cli.status_i2p_error"
	case "disabled":
		key = "cli.status_i2p_disabled"
	}
	return i18n.T(language, key, values)
}
