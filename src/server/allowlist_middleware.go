package server

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/apimgr/zipcodes/src/config"
)

type allowlistedContextKey struct{}

func allowlistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isIPAllowlisted(config.Get(), requestClientIP(r)) {
			r = r.WithContext(context.WithValue(r.Context(), allowlistedContextKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

func requestIsAllowlisted(r *http.Request) bool {
	allowlisted, _ := r.Context().Value(allowlistedContextKey{}).(bool)
	return allowlisted
}

func isIPAllowlisted(cfg *config.ServerConfig, address string) bool {
	if cfg == nil {
		return false
	}
	ip, ok := normalizeProxyIP(address)
	if !ok {
		return false
	}
	for _, entry := range cfg.Server.Security.Allowlist {
		network, err := netip.ParsePrefix(entry.CIDR)
		if err == nil && network.Masked().Contains(ip) {
			return true
		}
	}
	return false
}
