package server

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
)

type (
	listenPortKey struct{}
	torRequestKey struct{}
	i2pRequestKey struct{}
)

func withListenPort(next http.Handler, port string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), listenPortKey{}, port))
		next.ServeHTTP(w, r)
	})
}

func baseURLMiddleware(next http.Handler, base string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if base == "" || base == "/" {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == base {
			r.URL.Path = "/"
		} else if strings.HasPrefix(r.URL.Path, base+"/") {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, base)
		} else if r.URL.Path != "/robots.txt" && r.URL.Path != "/sitemap.xml" && r.URL.Path != "/security.txt" && r.URL.Path != "/.well-known/security.txt" && r.URL.Path != "/.well-known/llms.txt" && r.URL.Path != "/.well-known/pgp-key.asc" && r.URL.Path != "/llms.txt" {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// BuildURL constructs an absolute URL from the validated request context.
func BuildURL(r *http.Request, path string) string {
	proto, host, port := sURLVars(r)
	return absoluteURL(proto, host, port, requestBasePath(r), path)
}

func BuildAbsoluteURL(r *http.Request, path string) (string, bool) {
	proto, host, port := sURLVars(r)
	return buildAbsoluteURL(proto, host, port, requestBasePath(r), path)
}

func buildAbsoluteURL(proto, host, port, base, path string) (string, bool) {
	if host == "" {
		return "", false
	}
	return absoluteURL(proto, host, port, base, path), true
}

func absoluteURL(proto, host, port, base, path string) string {
	if host == "" {
		return base + path
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	authority := host
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.To4() == nil {
		authority = "[" + ip.String() + "]"
	}
	if port == "" {
		return proto + "://" + authority + base + path
	}
	return proto + "://" + net.JoinHostPort(host, port) + base + path
}

func requestPath(r *http.Request, path string) string {
	built := BuildURL(r, path)
	if built == "" {
		return pagePath(path)
	}
	resolved, err := url.Parse(built)
	if err != nil {
		return pagePath(path)
	}
	result := resolved.EscapedPath()
	if resolved.RawQuery != "" {
		result += "?" + resolved.RawQuery
	}
	if resolved.Fragment != "" {
		result += "#" + resolved.EscapedFragment()
	}
	return result
}

func requestBasePath(r *http.Request) string {
	base := configBaseURL()
	if trustedRequest(r) {
		for _, header := range []string{"X-Forwarded-Prefix", "X-Forwarded-Path", "X-Script-Name"} {
			if candidate := validBaseURL(r.Header.Get(header)); candidate != "" {
				base = candidate
				break
			}
		}
	}
	if base == "/" {
		return ""
	}
	return base
}

func requestIsHTTPS(r *http.Request) bool {
	proto, _, _ := sURLVars(r)
	return proto == "https"
}

func requestIsSecureContext(r *http.Request) bool {
	if isTorRequest(r) {
		return true
	}
	return requestIsHTTPS(r)
}

// GetURLVars returns the request's effective protocol, host, and non-default port.
func GetURLVars(r *http.Request) (proto, fqdn, port string) {
	return sURLVars(r)
}

// GetFQDN resolves the static public hostname for startup and background work.
func GetFQDN(_ string) string {
	return fallbackHost()
}

func assetURL(path, stamp string) string {
	return pagePath(path) + "?v=" + url.QueryEscape(stamp)
}

func assetURLForBase(base, path, stamp string) string {
	return pagePathForBase(base, path) + "?v=" + url.QueryEscape(stamp)
}

func pagePath(path string) string {
	return pagePathForBase(configBaseURL(), path)
}

func pagePathForBase(base, path string) string {
	if parsed, err := url.Parse(path); err == nil && (parsed.IsAbs() || strings.HasPrefix(path, "//")) {
		return path
	}
	if base == "/" {
		base = ""
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if base != "" && (path == base || strings.HasPrefix(path, base+"/")) {
		return path
	}
	return base + path
}

func sURLVars(r *http.Request) (string, string, string) {
	proto := "http"
	host, port := "", ""
	if r == nil {
		return proto, fallbackHost(), ""
	}
	if onion, ok := r.Context().Value(torRequestKey{}).(string); ok && onion != "" {
		return "http", onion, ""
	}
	if address, ok := r.Context().Value(i2pRequestKey{}).(string); ok && address != "" {
		return "http", address, ""
	}
	trusted := trustedRequest(r)
	protoResolved := false
	if trusted {
		value := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
		if value == "http" || value == "https" {
			proto = value
			protoResolved = true
		}
		if !protoResolved && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")), "on") {
			proto = "https"
			protoResolved = true
		}
		if !protoResolved {
			value = strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Url-Scheme"), ",")[0]))
			if value == "http" || value == "https" {
				proto = value
				protoResolved = true
			}
		}
	}
	if !protoResolved && r.TLS != nil {
		proto = "https"
	}
	if candidate := forwardedHost(r, trusted); candidate != "" {
		host, port = candidateHost(candidate)
	}
	if host == "" {
		candidate, candidatePort := candidateHost(r.Host)
		if validURLHost(candidate) && allowedHost(candidate) {
			host, port = candidate, candidatePort
		}
	}
	if host == "" {
		host = fallbackHost()
	}
	if trusted && port == "" {
		candidate := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Port"), ",")[0])
		if validPort(candidate) {
			port = candidate
		}
	}
	if port == "" {
		port = configuredPort(r)
	}
	if (proto == "http" && port == "80") || (proto == "https" && port == "443") {
		port = ""
	}
	return proto, host, port
}

func trustedRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	trusted, _ := r.Context().Value(trustedPeerKey{}).(bool)
	return trusted
}

func forwardedHost(r *http.Request, trusted bool) string {
	if !trusted {
		return ""
	}
	for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
		candidate := strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0])
		host, _ := candidateHost(candidate)
		if validURLHost(host) && allowedHost(host) {
			return candidate
		}
	}
	return ""
}

func candidateHost(value string) (string, string) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, " /\\@?#") {
		return "", ""
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
			return strings.Trim(value, "[]"), ""
		}
		return value, ""
	}
	if !validPort(port) {
		return "", ""
	}
	return strings.Trim(host, "[]"), port
}

func validFQDN(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) == 0 || len(host) > 253 || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(strings.ToLower(host), ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

func validURLHost(host string) bool {
	return !strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") && validFQDN(host)
}

func validPort(port string) bool {
	if port == "" {
		return false
	}
	value, err := strconv.Atoi(port)
	return err == nil && value > 0 && value <= 65535
}

func allowedHost(host string) bool {
	configured := strings.TrimSpace(os.Getenv("DOMAIN"))
	if configured == "" {
		return true
	}
	for _, allowed := range strings.Split(configured, ",") {
		allowed = strings.ToLower(strings.TrimSpace(allowed))
		if allowed == strings.ToLower(host) || (strings.HasPrefix(allowed, "*.") && strings.HasSuffix(strings.ToLower(host), allowed[1:])) {
			return true
		}
	}
	return false
}

func fallbackHost() string {
	hostname, _ := os.Hostname()
	ipv6, ipv4 := publicInterfaceHosts()
	return resolveFallbackHost(os.Getenv("DOMAIN"), hostname, os.Getenv("HOSTNAME"), ipv6, ipv4)
}

func resolveFallbackHost(domain, hostname, hostEnv, ipv6, ipv4 string) string {
	if domain != "" {
		if primary := strings.TrimSpace(strings.Split(domain, ",")[0]); validURLHost(primary) {
			return primary
		}
	}
	if hostname = strings.TrimSpace(hostname); validURLHost(hostname) {
		return hostname
	}
	if hostEnv = strings.TrimSpace(hostEnv); validURLHost(hostEnv) {
		return hostEnv
	}
	if ip := net.ParseIP(ipv6); ip != nil && ip.To4() == nil && validPublicIP(ip) {
		return ip.String()
	}
	if ip := net.ParseIP(ipv4); ip != nil && ip.To4() != nil && validPublicIP(ip) {
		return ip.String()
	}
	return ""
}

func publicInterfaceHosts() (string, string) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", ""
	}
	var ipv6, ipv4 string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			parsed, ok := netip.AddrFromSlice(ip)
			if !ok {
				continue
			}
			parsed = parsed.Unmap()
			ip = net.ParseIP(parsed.String())
			if !validPublicIP(ip) {
				continue
			}
			if parsed.Is6() && ipv6 == "" {
				ipv6 = parsed.String()
			} else if parsed.Is4() && ipv4 == "" {
				ipv4 = parsed.String()
			}
		}
	}
	return ipv6, ipv4
}

func validPublicIP(ip net.IP) bool {
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func configBaseURL() string {
	return validBaseURL(config.Get().Server.BaseURL)
}

func configuredPort(r *http.Request) string {
	if r != nil {
		if value, ok := r.Context().Value(listenPortKey{}).(string); ok && validPort(value) {
			return value
		}
	}
	if value := strings.TrimSpace(os.Getenv("PORT")); validPort(value) {
		return value
	}
	value := strings.TrimSpace(config.Get().Server.Port)
	if validPort(value) {
		return value
	}
	return ""
}

func validBaseURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return "/"
	}
	if !strings.HasPrefix(value, "/") || strings.Contains(value, "//") || strings.ContainsAny(value, "?#\\") || strings.Contains(value, "..") {
		return ""
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '/' && char != '-' && char != '_' {
			return ""
		}
	}
	return strings.TrimSuffix(value, "/")
}
