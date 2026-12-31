package svcmgr

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/paths"
)

// ServiceStatusSummary contains the status fields shown by the service help.
type ServiceStatusSummary struct {
	Installed bool
	State     string
	AutoStart bool
	PID       int
}

var serviceStatusOutput = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// CurrentServiceStatus inspects the detected service manager without printing
// its provider-specific output.
func CurrentServiceStatus(pidPath string) ServiceStatusSummary {
	manager := detectServiceManager()
	installed := serviceInstalled(manager)
	autoStart := serviceAutoStartEnabled(manager)
	running := serviceRunning(manager)
	state := "stopped"
	if running {
		state = "running"
	} else if installed && !autoStart {
		state = "disabled"
	}
	summary := ServiceStatusSummary{Installed: installed, State: state, AutoStart: autoStart}
	if running && pidPath != "" {
		if active, pid, err := paths.CheckPIDFile(pidPath); err == nil && active {
			summary.PID = pid
		}
	}
	return summary
}

func serviceInstalled(manager ServiceType) bool {
	switch manager {
	case ServiceSystemd:
		if userServiceManager() {
			path, err := userServicePath(manager)
			return err == nil && servicePathExists(path)
		}
		return servicePathExists(rootedPath(filepath.Join("/etc/systemd/system", appName+".service")))
	case ServiceOpenRC, ServiceSysV:
		return servicePathExists(rootedPath(filepath.Join("/etc/init.d", appName)))
	case ServiceRunit:
		return servicePathExists(rootedPath(filepath.Join("/etc/sv", appName, "run")))
	case ServiceS6:
		return servicePathExists(rootedPath(filepath.Join("/etc/s6/sv", appName, "run")))
	case ServiceLaunchd:
		if userServiceManager() {
			path, err := userServicePath(manager)
			return err == nil && servicePathExists(path)
		}
		return servicePathExists(rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist")))
	case ServiceWindows:
		_, err := serviceStatusOutput("sc.exe", "query", appName)
		return err == nil
	case ServiceBSDRC:
		return servicePathExists(rootedPath(filepath.Join("/usr/local/etc/rc.d", appName))) || servicePathExists(rootedPath(filepath.Join("/etc/rc.d", appName)))
	default:
		return false
	}
}

func serviceRunning(manager ServiceType) bool {
	var name string
	var args []string
	switch manager {
	case ServiceSystemd:
		name, args = "systemctl", []string{"is-active", appName}
		if userServiceManager() {
			args = append([]string{"--user"}, args...)
		}
	case ServiceOpenRC:
		name, args = "rc-service", []string{appName, "status"}
	case ServiceSysV:
		name, args = "service", []string{appName, "status"}
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return false
		}
		name, args = "sv", []string{"status", path}
	case ServiceS6:
		scanDir := serviceS6ScanDirectory()
		if scanDir == "" {
			return false
		}
		name, args = "s6-svstat", []string{filepath.Join(scanDir, appName)}
	case ServiceLaunchd:
		name, args = "launchctl", []string{"list", plistName}
	case ServiceWindows:
		name, args = "sc.exe", []string{"query", appName}
	case ServiceBSDRC:
		name, args = "service", []string{appName, "status"}
	default:
		return false
	}
	output, err := serviceStatusOutput(name, args...)
	if err != nil {
		return false
	}
	value := strings.ToLower(string(output))
	switch manager {
	case ServiceSystemd:
		return strings.TrimSpace(value) == "active"
	case ServiceOpenRC:
		return strings.Contains(value, "status: started")
	case ServiceRunit:
		return strings.HasPrefix(strings.TrimSpace(value), "run:")
	case ServiceS6:
		return value == "up" || strings.HasPrefix(value, "up ")
	case ServiceLaunchd:
		fields := strings.Fields(value)
		return len(fields) >= 3 && fields[len(fields)-1] == strings.ToLower(plistName) && fields[0] != "-"
	case ServiceWindows:
		return strings.Contains(value, "state") && strings.Contains(value, "running")
	default:
		return strings.Contains(value, "running") || strings.Contains(value, "started")
	}
}

func serviceAutoStartEnabled(manager ServiceType) bool {
	var name string
	var args []string
	switch manager {
	case ServiceSystemd:
		name, args = "systemctl", []string{"is-enabled", appName}
		if userServiceManager() {
			args = append([]string{"--user"}, args...)
		}
		output, err := serviceStatusOutput(name, args...)
		return err == nil && strings.TrimSpace(string(output)) == "enabled"
	case ServiceOpenRC:
		output, err := serviceStatusOutput("rc-update", "show", "default")
		return err == nil && strings.Contains(string(output), appName)
	case ServiceSysV:
		for _, pattern := range []string{"/etc/rc*.d/S??" + appName, "/etc/rc.d/rc*.d/S??" + appName} {
			matches, err := filepath.Glob(rootedPath(pattern))
			if err == nil && len(matches) > 0 {
				return true
			}
		}
		return false
	case ServiceRunit:
		path, err := runitServicePath()
		return err == nil && servicePathExists(path)
	case ServiceS6:
		scanDir := serviceS6ScanDirectory()
		return scanDir != "" && servicePathExists(filepath.Join(scanDir, appName))
	case ServiceLaunchd:
		domain := "system"
		if userServiceManager() {
			domain = "gui/" + strconv.Itoa(serviceEUID())
		}
		output, err := serviceStatusOutput("launchctl", "print-disabled", domain)
		if err != nil {
			return false
		}
		for _, line := range strings.Split(string(output), "\n") {
			if strings.Contains(line, plistName) {
				return strings.Contains(line, "=> false")
			}
		}
		return false
	case ServiceWindows:
		output, err := serviceStatusOutput("sc.exe", "qc", appName)
		return err == nil && strings.Contains(strings.ToUpper(string(output)), "AUTO_START")
	case ServiceBSDRC:
		output, err := serviceStatusOutput("sysrc", "-n", appName+"_enable")
		return err == nil && strings.EqualFold(strings.TrimSpace(string(output)), "YES")
	default:
		return false
	}
}
