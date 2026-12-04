package config

import (
	"os"
	"strings"
)

func isApplicationContainer() bool {
	if os.Getenv("INVOCATION_ID") != "" || os.Getenv("RC_SVCNAME") != "" {
		return false
	}
	if os.Getppid() == 1 {
		if _, err := os.Stat("/run/openrc"); err == nil {
			return false
		}
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv", "/dev/lxc"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" || os.Getenv("container") != "" {
		return true
	}
	if data, err := os.ReadFile("/proc/1/comm"); err == nil && isApplicationInit(string(data)) {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		lower := strings.ToLower(string(data))
		for _, marker := range []string{"docker", "kubepods", "lxc"} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

func isApplicationInit(value string) bool {
	name := strings.ToLower(strings.TrimSpace(value))
	switch name {
	case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit":
		return true
	default:
		return false
	}
}
