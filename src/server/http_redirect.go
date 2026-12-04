package server

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

func (s *Server) HTTPRedirectMiddleware(next http.Handler, httpsPort, fqdn string, domains []string) http.Handler {
	port, err := strconv.Atoi(strings.TrimSpace(httpsPort))
	if err != nil || port < 1 || port > 65535 {
		return next
	}
	primary := canonicalRedirectHost(fqdn)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = s.markTorRequest(r)
		if strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") || loopbackPeer(r.RemoteAddr) || isOverlayHost(r) {
			next.ServeHTTP(w, r)
			return
		}
		allowed := redirectAllowedHosts(s, primary, domains)
		requestHost, _ := candidateHost(r.Host)
		requestHost = canonicalRedirectHost(requestHost)
		targetHost := primary
		if _, ok := allowed[requestHost]; ok {
			targetHost = requestHost
		}
		if targetHost == "" {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		authority := targetHost
		if port == 443 {
			if ip := net.ParseIP(targetHost); ip != nil && strings.Contains(targetHost, ":") {
				authority = "[" + targetHost + "]"
			}
		} else {
			authority = net.JoinHostPort(targetHost, strconv.Itoa(port))
		}
		location := (&url.URL{Scheme: "https", Host: authority, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery}).String()
		w.Header().Set("Location", location)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusPermanentRedirect)
	})
}

func redirectAllowedHosts(s *Server, fqdn string, initialDomains []string) map[string]struct{} {
	domains := initialDomains
	if s != nil {
		if cfg := s.configSnapshot(); cfg != nil {
			configured := cfg.Server.SSL.LetsEncrypt.Domains
			if len(configured) > 0 {
				domains = configured
			} else {
				domains = append([]string{fqdn}, strings.Split(os.Getenv("DOMAIN"), ",")...)
			}
		}
	}
	allowed := make(map[string]struct{}, len(domains)+1)
	if fqdn != "" {
		allowed[fqdn] = struct{}{}
	}
	for _, domain := range domains {
		host, _ := candidateHost(strings.TrimSpace(domain))
		host = canonicalRedirectHost(host)
		if host != "" {
			allowed[host] = struct{}{}
		}
	}
	return allowed
}

func canonicalRedirectHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(strings.Trim(host, "[]")), "."))
}

func loopbackPeer(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = strings.Trim(address, "[]")
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
