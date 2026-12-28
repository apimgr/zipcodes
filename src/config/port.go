package config

import (
	"fmt"
	"strconv"
	"strings"
)

// ParsePortSpec parses a single server port or an HTTP,HTTPS pair.
func ParsePortSpec(value string) ([]int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	values := strings.Split(strings.ReplaceAll(value, ":", ","), ",")
	if len(values) > 2 {
		return nil, fmt.Errorf("server port must contain one or two ports")
	}
	ports := make([]int, len(values))
	for index, item := range values {
		item = strings.TrimSpace(item)
		if len(values) == 2 && index == 0 && IsFalsy(item) {
			ports[index] = 0
			continue
		}
		if item == "" {
			return nil, fmt.Errorf("server port must contain one or two ports")
		}
		port, err := strconv.Atoi(item)
		minimum := 1
		if len(values) == 2 && index == 0 {
			minimum = 0
		}
		if err != nil || port < minimum || port > 65535 {
			return nil, fmt.Errorf("server port %q must be between 1 and 65535", item)
		}
		ports[index] = port
	}
	return ports, nil
}
