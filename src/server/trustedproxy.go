package server

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

type (
	originalPeerKey struct{}
	trustedPeerKey  struct{}
)

var builtInTrustedProxyCIDRs = []string{
	"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12",
	"192.168.0.0/16", "fc00::/7", "169.254.0.0/16", "fe80::/10",
}

func buildTrustedProxies(listenAddress string, additional []string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, len(builtInTrustedProxyCIDRs)+len(additional)+1)
	addCIDR := func(value string) {
		_, network, err := net.ParseCIDR(value)
		if err == nil {
			networks = append(networks, network)
		}
	}
	for _, value := range builtInTrustedProxyCIDRs {
		addCIDR(value)
	}
	if ip := parseListenIP(listenAddress); ip != nil {
		if ipv4 := ip.To4(); ipv4 != nil {
			addCIDR(ipv4.Mask(net.CIDRMask(24, 32)).String() + "/24")
		} else {
			addCIDR(ip.Mask(net.CIDRMask(64, 128)).String() + "/64")
		}
	}
	for _, value := range additional {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, "/") {
			addCIDR(value)
			continue
		}
		if ip := net.ParseIP(value); ip != nil {
			if ipv4 := ip.To4(); ipv4 != nil {
				addCIDR(ipv4.String() + "/32")
			} else {
				addCIDR(ip.String() + "/128")
			}
			continue
		}
		addresses, err := net.LookupIP(value)
		if err != nil {
			continue
		}
		for _, ip := range addresses {
			if ipv4 := ip.To4(); ipv4 != nil {
				addCIDR(ipv4.String() + "/32")
			} else {
				addCIDR(ip.String() + "/128")
			}
		}
	}
	return networks
}

func parseListenIP(address string) net.IP {
	address = strings.TrimSpace(address)
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	address = strings.Trim(address, "[]")
	if address == "" || address == "0.0.0.0" || address == "::" {
		return nil
	}
	return net.ParseIP(address)
}

func (s *Server) isTrustedPeer(r *http.Request) bool {
	peer := r.RemoteAddr
	if original, ok := r.Context().Value(originalPeerKey{}).(string); ok {
		peer = original
	}
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	ip, ok := normalizeProxyIP(peer)
	if !ok {
		return false
	}
	return s.isTrustedIP(ip)
}

func (s *Server) isTrustedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	for _, network := range s.trustedProxies {
		if network.Contains(net.IP(ip.AsSlice())) {
			return true
		}
	}
	return false
}

// TrustedProxyRanges returns the active normalized trusted proxy CIDRs.
func (s *Server) TrustedProxyRanges() []string {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	ranges := make([]string, 0, len(s.trustedProxies))
	for _, network := range s.trustedProxies {
		ranges = append(ranges, network.String())
	}
	return ranges
}

func (s *Server) trustedProxyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isTorRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		originalPeer := r.RemoteAddr
		r = r.WithContext(context.WithValue(r.Context(), originalPeerKey{}, originalPeer))
		trusted := s.isTrustedPeer(r)
		r = r.WithContext(context.WithValue(r.Context(), trustedPeerKey{}, trusted))
		clientIP, clientIPValid := normalizeProxyIP(originalPeer)
		if trusted {
			if resolved := s.clientIPFromHeaders(r); resolved != "" {
				if normalized, ok := normalizeProxyIP(resolved); ok {
					clientIP, clientIPValid = normalized, true
				}
			}
		}
		if clientIPValid {
			r.RemoteAddr = clientIP.String()
		} else {
			r.RemoteAddr = "unknown"
		}
		next.ServeHTTP(w, r)
	})
}

var clientIPHeaderOrder = []string{"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"}

func (s *Server) clientIPFromHeaders(r *http.Request) string {
	peer := originalPeer(r)
	peerIP, peerOK := normalizeProxyIP(peer)
	if !peerOK {
		return ""
	}
	header := strings.TrimSpace(s.configSnapshot().Server.TrustedProxies.ClientIPHeader)
	if header == "" || strings.EqualFold(header, "auto") {
		for _, candidate := range clientIPHeaderOrder {
			if ip, ok := s.clientIPFromHeader(r, candidate); ok {
				return ip.String()
			}
		}
		return peerIP.String()
	}
	for _, candidate := range clientIPHeaderOrder {
		if strings.EqualFold(header, candidate) {
			if ip, ok := s.clientIPFromHeader(r, candidate); ok {
				return ip.String()
			}
			return peerIP.String()
		}
	}
	return peerIP.String()
}

func originalPeer(r *http.Request) string {
	if original, ok := r.Context().Value(originalPeerKey{}).(string); ok {
		return original
	}
	return r.RemoteAddr
}

func (s *Server) clientIPFromHeader(r *http.Request, header string) (netip.Addr, bool) {
	values := r.Header.Values(header)
	if len(values) == 0 {
		return netip.Addr{}, false
	}
	switch header {
	case "X-Forwarded-For":
		return s.resolveProxyChain(strings.Join(values, ","), false)
	case "Forwarded":
		return s.resolveProxyChain(strings.Join(values, ","), true)
	default:
		return normalizeProxyIP(values[0])
	}
}

func (s *Server) resolveProxyChain(value string, forwarded bool) (netip.Addr, bool) {
	hops := strings.Split(value, ",")
	if forwarded {
		hops = forwardedForHops(hops)
	}
	if len(hops) > 32 {
		hops = hops[len(hops)-32:]
	}
	var nearest, leftmost netip.Addr
	foundNearest := false
	for index := len(hops) - 1; index >= 0; index-- {
		ip, valid := normalizeProxyIP(hops[index])
		if !valid {
			if foundNearest {
				return nearest, true
			}
			return netip.Addr{}, false
		}
		leftmost = ip
		if !foundNearest {
			nearest = ip
			foundNearest = true
		}
		if !s.isTrustedIP(ip) {
			return ip, true
		}
	}
	if foundNearest {
		return leftmost, true
	}
	return netip.Addr{}, false
}

func forwardedForHops(elements []string) []string {
	hops := make([]string, 0, len(elements))
	for _, element := range elements {
		var value string
		for _, parameter := range strings.Split(element, ";") {
			name, candidate, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if found && strings.EqualFold(strings.TrimSpace(name), "for") {
				value = strings.TrimSpace(candidate)
				if strings.HasPrefix(value, `"`) {
					if unquoted, err := strconv.Unquote(value); err == nil {
						value = unquoted
					} else {
						value = ""
					}
				}
				break
			}
		}
		hops = append(hops, value)
	}
	return hops
}

func normalizeProxyIP(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "unknown") || strings.HasPrefix(value, "_") {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	} else if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, false
	}
	return address.WithZone("").Unmap(), true
}
