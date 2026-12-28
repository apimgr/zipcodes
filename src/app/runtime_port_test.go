package app

import (
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestHTTPSOnlyPortPairSkipsHTTPListener(t *testing.T) {
	for _, input := range []string{"0,8443", "0:8443", "none,8443", "none:8443"} {
		ports, err := config.ParsePortSpec(input)
		if err != nil {
			t.Fatalf("parse %q: %v", input, err)
		}
		canonical := make([]string, len(ports))
		for index, port := range ports {
			canonical[index] = strconv.Itoa(port)
		}
		portSpec := strings.Join(canonical, ",")
		if !httpsOnlyPortPair(portSpec, 0) {
			t.Errorf("%q did not disable the HTTP listener after normalization", input)
		}
		if httpsOnlyPortPair(portSpec, 1) {
			t.Errorf("%q disabled its HTTPS listener after normalization", input)
		}
		if !tlsListenerConfigured(config.DefaultConfig(), portSpec, 1) {
			t.Errorf("%q did not mark its second listener as TLS", input)
		}
	}
	if httpsOnlyPortPair("8080,8443", 0) || httpsOnlyPortPair("443", 0) {
		t.Fatal("a normal HTTP listener was marked disabled")
	}
}
