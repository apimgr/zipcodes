package app

import "github.com/apimgr/zipcodes/src/common/i18n"

func daemonStartedMessage(language string, pid int) string {
	return i18n.T(language, "cli.daemon_started", map[string]any{"pid": pid})
}

func windowsDaemonMessages(language string) (string, string) {
	return i18n.T(language, "cli.windows_daemon_warning", nil), i18n.T(language, "cli.windows_daemon_install_hint", nil)
}
