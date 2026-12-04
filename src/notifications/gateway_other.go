//go:build !linux && !windows

package notifications

import (
	"net/netip"
	"os/exec"
	"strings"
)

func defaultGateway() string {
	out, err := exec.Command("route", "-n", "get", "default").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "gateway:" {
			if ip, parseErr := netip.ParseAddr(fields[1]); parseErr == nil {
				return ip.String()
			}
		}
	}
	return ""
}
