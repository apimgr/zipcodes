//go:build windows

package notifications

import (
	"net/netip"
	"os/exec"
	"strings"
)

func defaultGateway() string {
	out, err := exec.Command("route", "PRINT", "-4").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "0.0.0.0" || fields[1] != "0.0.0.0" {
			continue
		}
		if ip, parseErr := netip.ParseAddr(fields[2]); parseErr == nil && ip.Is4() {
			return ip.String()
		}
	}
	return ""
}
