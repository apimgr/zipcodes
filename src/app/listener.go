package app

import (
	"fmt"
	"log"
	"math/rand"
	"net"
	"strconv"
	"strings"
	"sync"
)

var ipv4FallbackWarning sync.Once

func selectAvailableServerPort(address string, listen func(string, string) (net.Listener, error)) (string, error) {
	if listen == nil {
		listen = net.Listen
	}
	start := rand.Intn(1000)
	for offset := range 1000 {
		port := strconv.Itoa(64000 + (start+offset)%1000)
		listener, _, err := listenWithIPv4Fallback(listen, address, port)
		if err != nil {
			continue
		}
		if err := listener.Close(); err != nil {
			return "", fmt.Errorf("release available server port %s: %w", port, err)
		}
		return port, nil
	}
	return "", fmt.Errorf("no unused port is available in 64000-64999")
}

func listenWithIPv4Fallback(listen func(string, string) (net.Listener, error), address, port string) (net.Listener, string, error) {
	if listen == nil {
		listen = net.Listen
	}
	address = strings.TrimSpace(address)
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		address = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	}
	listener, err := listen("tcp", net.JoinHostPort(address, port))
	if err == nil {
		return listener, address, nil
	}
	if address != "::" || !ipv6Unavailable(err) {
		return nil, address, err
	}
	listener, fallbackErr := listen("tcp", net.JoinHostPort("0.0.0.0", port))
	if fallbackErr != nil {
		return nil, address, fmt.Errorf("IPv6 listener failed (%v), IPv4 fallback failed: %w", err, fallbackErr)
	}
	ipv4FallbackWarning.Do(func() {
		log.Printf("WARN IPv6 listener unavailable; using IPv4 wildcard address")
	})
	return listener, "0.0.0.0", nil
}

func ipv6Unavailable(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "address family not supported") || strings.Contains(message, "protocol not supported") || strings.Contains(message, "address family unavailable")
}
