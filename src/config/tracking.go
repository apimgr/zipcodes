package config

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	googleTrackingIDPattern = regexp.MustCompile(`^(UA-[0-9]+-[0-9]+|G-[A-Z0-9]+)$`)
	trackingDomainPattern   = regexp.MustCompile(`(?i)^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	trackingUUIDPattern     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func normalizeAnalyticsTracking(cfg *AnalyticsTrackingConfig) string {
	cfg.Type = strings.ToLower(strings.TrimSpace(cfg.Type))
	cfg.ID = strings.TrimSpace(cfg.ID)
	cfg.URL = strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if cfg.Type == "" || cfg.Type == "none" {
		*cfg = AnalyticsTrackingConfig{}
		return ""
	}

	field := ""
	switch cfg.Type {
	case "google":
		if !googleTrackingIDPattern.MatchString(cfg.ID) {
			field = "id"
		}
	case "matomo", "piwik":
		if _, err := strconv.ParseUint(cfg.ID, 10, 32); err != nil || cfg.ID == "" {
			field = "id"
		} else if cfg.URL == "" || !validTrackingURL(cfg.URL) {
			field = "url"
		}
	case "owa":
		if cfg.ID == "" {
			field = "id"
		} else if cfg.URL == "" || !validTrackingURL(cfg.URL) {
			field = "url"
		}
	case "fathom":
		if cfg.ID == "" {
			field = "id"
		} else if cfg.URL != "" && !validTrackingURL(cfg.URL) {
			field = "url"
		}
	case "plausible":
		if !trackingDomainPattern.MatchString(cfg.ID) {
			field = "id"
		} else if cfg.URL != "" && !validTrackingURL(cfg.URL) {
			field = "url"
		}
	case "umami":
		if !trackingUUIDPattern.MatchString(cfg.ID) {
			field = "id"
		} else if cfg.URL == "" || !validTrackingURL(cfg.URL) {
			field = "url"
		}
	case "simple":
		cfg.ID = ""
		cfg.URL = ""
	case "cloudflare":
		if cfg.ID == "" {
			field = "id"
		}
		cfg.URL = ""
	default:
		field = "type"
	}
	if field != "" {
		*cfg = AnalyticsTrackingConfig{}
	}
	return field
}

func validTrackingURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != "" && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
}
