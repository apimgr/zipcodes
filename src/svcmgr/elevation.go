package svcmgr

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

var (
	serviceElevationTTY      = terminalAvailable
	serviceElevationElevated = platformIsElevated
	serviceElevationCan      = platformCanElevate
	serviceElevationRun      = platformRunElevated
	serviceElevationGUI      = platformGUIConsentAvailable
)

// HandleServiceElevation handles an explicitly requested operation that needs
// system-service privileges. It returns handled=false when normal dispatch is
// appropriate, including help and operations that target a user service.
func HandleServiceElevation(command string, language string, args []string) (bool, error) {
	if command == "--help" || serviceElevationElevated() {
		return false, nil
	}

	manager := detectServiceManager()
	install := command == "--install"
	userCapable := manager == ServiceSystemd || manager == ServiceLaunchd
	if !install && userCapable && userServiceInstalled(manager) {
		return false, nil
	}
	systemTarget := install && manager != ServiceUnknown || systemServiceInstalled(manager)
	if !systemTarget {
		return false, nil
	}

	if !serviceElevationCan() || (!serviceElevationTTY() && !serviceElevationGUI()) {
		return servicePrivilegeFallback(command, manager, userCapable, language)
	}

	if serviceElevationTTY() && !confirmPrivilegeRequest(language, command) {
		return servicePrivilegeFallback(command, manager, userCapable, language)
	}

	if len(args) == 0 {
		return true, errors.New("cannot determine the original service command")
	}
	relaunchArgs := append([]string(nil), args...)
	executable, err := os.Executable()
	if err != nil {
		return true, fmt.Errorf("resolve executable for privileged relaunch: %w", err)
	}
	if !filepath.IsAbs(executable) {
		executable, err = filepath.Abs(executable)
		if err != nil {
			return true, fmt.Errorf("resolve executable path for privileged relaunch: %w", err)
		}
	}
	relaunchArgs[0] = executable
	if err := serviceElevationRun(relaunchArgs, language); err == nil {
		return true, nil
	}

	return servicePrivilegeFallback(command, manager, userCapable, language)
}

func servicePrivilegeFallback(command string, manager ServiceType, userCapable bool, language string) (bool, error) {
	if userCapable {
		if command == "--install" {
			return false, nil
		}
		if userServiceInstalled(manager) {
			return false, nil
		}
	}
	return true, fmt.Errorf("%s", i18n.T(language, "cli.service_privilege_required", nil))
}

func confirmPrivilegeRequest(language, command string) bool {
	if !serviceElevationTTY() {
		return false
	}
	var label string
	if command == "--install" {
		label = i18n.T(language, "cli.service_install_label", nil)
	} else {
		label = i18n.T(language, "cli.service_manage_label", nil)
	}
	fmt.Fprintln(os.Stderr, i18n.T(language, "cli.requires_privileges", map[string]any{"action": label}))
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.escalate_prompt", nil))
	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false
	}
	response = strings.ToLower(strings.TrimSpace(response))
	return response == "" || response == "y" || response == "yes" || response == affirmativeTranslation(language)
}

func affirmativeTranslation(language string) string {
	switch strings.ToLower(language) {
	case "es", "it":
		return "s"
	case "fr":
		return "o"
	case "de":
		return "j"
	case "ar":
		return "ن"
	default:
		return "y"
	}
}

func systemServiceInstalled(manager ServiceType) bool {
	switch manager {
	case ServiceSystemd:
		return servicePathExists(rootedPath("/etc/systemd/system/" + appName + ".service"))
	case ServiceOpenRC, ServiceSysV:
		return servicePathExists(rootedPath("/etc/init.d/" + appName))
	case ServiceRunit:
		return servicePathExists(rootedPath("/etc/sv/" + appName + "/run"))
	case ServiceS6:
		return servicePathExists(rootedPath("/etc/s6/sv/" + appName + "/run"))
	case ServiceLaunchd:
		return servicePathExists(rootedPath("/Library/LaunchDaemons/" + plistName + ".plist"))
	case ServiceBSDRC:
		return servicePathExists(rootedPath("/usr/local/etc/rc.d/"+appName)) || servicePathExists(rootedPath("/etc/rc.d/"+appName))
	case ServiceWindows:
		_, err := serviceStatusOutput("sc.exe", "query", appName)
		return err == nil
	default:
		return false
	}
}

func userServiceInstalled(manager ServiceType) bool {
	if manager != ServiceSystemd && manager != ServiceLaunchd {
		return false
	}
	path, err := userServicePath(manager)
	return err == nil && servicePathExists(path)
}
