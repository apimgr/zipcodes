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
	values := strings.Split(value, ",")
	if len(values) > 2 {
		return nil, fmt.Errorf("server port must contain one or two ports")
	}
	ports := make([]int, len(values))
	for index, item := range values {
		item = strings.TrimSpace(item)
		port, err := strconv.Atoi(item)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("server port %q must be between 1 and 65535", item)
		}
		ports[index] = port
	}
	return ports, nil
}
