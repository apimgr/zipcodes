package server

import (
	"log"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/geoip"
)

var geoIPCountryUnavailableWarning sync.Once

func (s *Server) geoIPCountryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		settings := s.configSnapshot().Server.GeoIP
		if denied := s.contentRestrictionsForRequest(r, settings); len(denied) > 0 {
			r = r.WithContext(contentpolicy.WithDenied(r.Context(), denied))
		}
		if requestIsAllowlisted(r) {
			next.ServeHTTP(w, r)
			return
		}
		if len(settings.DenyCountries) == 0 && len(settings.AllowCountries) == 0 && settings.UnknownBehavior != "deny" && settings.TorBehavior != "deny" {
			next.ServeHTTP(w, r)
			return
		}
		if isTorRequest(r) {
			if settings.TorBehavior != "deny" {
				next.ServeHTTP(w, r)
				return
			}
			s.denyGeoIPRequest(w, r, "TOR", "")
			return
		}
		clientIP := requestClientIP(r)
		if clientIP == "" || isNonPublicIP(clientIP) || s.isCountryAllowlisted(clientIP) {
			next.ServeHTTP(w, r)
			return
		}
		if !geoip.DatabaseAvailable("country") {
			geoIPCountryUnavailableWarning.Do(func() {
				log.Printf("GeoIP country restriction is configured but the country database is unavailable; requests will fail open")
			})
			next.ServeHTTP(w, r)
			return
		}
		location, err := geoip.LookupOrIP(clientIP)
		if err != nil || location == nil {
			next.ServeHTTP(w, r)
			return
		}
		country := strings.ToUpper(location.CountryCode)
		denied, selector := geoIPRequestDenied(settings, false, country)
		if !denied {
			next.ServeHTTP(w, r)
			return
		}
		s.denyGeoIPRequest(w, r, selector, clientIP)
	})
}

func (s *Server) contentRestrictionsForRequest(r *http.Request, settings config.GeoIPConfig) map[string]struct{} {
	if len(settings.ContentRestrictions) == 0 {
		return nil
	}
	if !geoip.DatabaseAvailable("country") {
		return nil
	}
	selector := ""
	if isTorRequest(r) {
		selector = "TOR"
	} else if clientIP := requestClientIP(r); clientIP != "" {
		if isNonPublicIP(clientIP) {
			selector = geoIPContentSelector(clientIP, false, "")
		} else if status, ok := geoip.DatabaseHealth()["geoip_country"]; ok && status != "error" {
			if location, err := geoip.LookupOrIP(clientIP); err == nil && location != nil {
				selector = geoIPContentSelector(clientIP, false, location.CountryCode)
			}
		}
	}
	if selector == "" {
		return nil
	}
	ids := make(map[string]struct{})
	for _, id := range settings.ContentRestrictions[selector] {
		ids[id] = struct{}{}
	}
	return ids
}

func geoIPContentSelector(clientIP string, tor bool, country string) string {
	if tor {
		return "TOR"
	}
	if clientIP == "" {
		return ""
	}
	if isNonPublicIP(clientIP) {
		return ""
	}
	if strings.TrimSpace(country) == "" {
		return "UNKNOWN"
	}
	return strings.ToUpper(strings.TrimSpace(country))
}

func (s *Server) denyGeoIPRequest(w http.ResponseWriter, r *http.Request, selector, clientIP string) {
	log.Printf("GeoIP request restriction denied request: selector=%s ip=%s path=%s", selector, clientIP, r.URL.Path)
	if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "security.country_blocked", auditRequestSource(r), s.auditClientIP(r), r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"country": selector}, false); err != nil {
		log.Printf("WARN could not record country restriction audit event")
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "COUNTRY_BLOCKED", "message": i18n.T(i18n.FromContext(r.Context()), "web.error.request_blocked_message", nil), "details": map[string]any{"country": selector}})
		return
	}
	lang := i18n.FromContext(r.Context())
	s.writePublicPageStatus(w, r, http.StatusForbidden, publicPage{Title: i18n.T(lang, "web.error.request_blocked_title", nil), PageHeading: i18n.T(lang, "web.error.request_blocked_title", nil), Lead: i18n.T(lang, "web.error.request_blocked_message", nil)})
}

func geoIPRequestDenied(settings config.GeoIPConfig, tor bool, country string) (bool, string) {
	if tor {
		return settings.TorBehavior == "deny", "TOR"
	}
	if country == "" {
		return settings.UnknownBehavior == "deny", "UNKNOWN"
	}
	if countryBlocked(settings, country) {
		return true, strings.ToUpper(country)
	}
	return false, strings.ToUpper(country)
}

func isNonPublicIP(address string) bool {
	ip := net.ParseIP(address)
	return ip == nil || !isPublicCountryAddress(ip)
}

func isPublicCountryAddress(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsUnspecified()
}

func countryBlocked(settings config.GeoIPConfig, country string) bool {
	if len(settings.AllowCountries) > 0 {
		return !containsCountry(settings.AllowCountries, country)
	}
	return containsCountry(settings.DenyCountries, country)
}

func requestClientIP(r *http.Request) string {
	if ip, ok := normalizeProxyIP(r.RemoteAddr); ok {
		return ip.String()
	}
	return ""
}

func containsCountry(countries []string, country string) bool {
	for _, value := range countries {
		if strings.EqualFold(value, country) {
			return true
		}
	}
	return false
}

func (s *Server) isCountryAllowlisted(address string) bool {
	return isIPAllowlisted(s.configSnapshot(), address)
}
