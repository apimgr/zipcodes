//go:build linux

package notifications

import (
	"encoding/hex"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

func defaultGateway() string {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 64)
		if err != nil || flags&1 == 0 {
			continue
		}
		bytes, err := hex.DecodeString(fields[2])
		if err != nil || len(bytes) != 4 {
			continue
		}
		return netip.AddrFrom4([4]byte{bytes[3], bytes[2], bytes[1], bytes[0]}).String()
	}
	return ""
}
