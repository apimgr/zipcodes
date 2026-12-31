package server

import (
	"encoding/json"
	"html"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
)

type analyticsTracker struct {
	tags           template.HTML
	body           string
	noscript       template.HTML
	scriptSources  []string
	connectSources []string
	imageSources   []string
}

func analyticsAllowed(r *http.Request, cfg *config.ServerConfig) bool {
	if r == nil || cfg == nil || !cfg.Server.Privacy.Cookies.Analytics.Enabled || !readCookieConsent(r).Analytics || privacySignalsForRequest(r).OptOut() || isOverlayHost(r) {
		return false
	}
	return cfg.Server.Tracking.Type != "" && cfg.Server.Tracking.Type != "none"
}

func analyticsProviderName(provider string) string {
	switch provider {
	case "google":
		return "Google Analytics"
	case "matomo":
		return "Matomo"
	case "piwik":
		return "Piwik"
	case "owa":
		return "Open Web Analytics"
	case "fathom":
		return "Fathom Analytics"
	case "plausible":
		return "Plausible"
	case "umami":
		return "Umami"
	case "simple":
		return "Simple Analytics"
	case "cloudflare":
		return "Cloudflare Web Analytics"
	default:
		return ""
	}
}

func analyticsTrackerFor(cfg config.AnalyticsTrackingConfig, scriptPath string) (analyticsTracker, bool) {
	id := html.EscapeString(cfg.ID)
	base := strings.TrimSuffix(cfg.URL, "/")
	tracker := analyticsTracker{}
	switch cfg.Type {
	case "google":
		if strings.HasPrefix(cfg.ID, "G-") {
			tracker.tags = template.HTML(`<script async src="https://www.googletagmanager.com/gtag/js?id=` + url.QueryEscape(cfg.ID) + `"></script>`)
			tracker.body = "window.dataLayer=window.dataLayer||[];function gtag(){dataLayer.push(arguments);}gtag('js',new Date());gtag('config'," + jsTrackingString(cfg.ID) + ");"
			tracker.scriptSources = []string{"https://www.googletagmanager.com"}
			tracker.connectSources = []string{"https://www.google-analytics.com"}
		} else {
			tracker.tags = template.HTML(`<script async src="https://www.google-analytics.com/analytics.js"></script>`)
			tracker.body = "window.ga=window.ga||function(){(ga.q=ga.q||[]).push(arguments)};ga.l=+new Date;ga('create'," + jsTrackingString(cfg.ID) + ",'auto');ga('send','pageview');"
			tracker.scriptSources = []string{"https://www.google-analytics.com"}
			tracker.connectSources = []string{"https://www.google-analytics.com"}
		}
	case "matomo", "piwik":
		tracker.body = "var _paq=window._paq=window._paq||[];_paq.push(['trackPageView']);_paq.push(['enableLinkTracking']);_paq.push(['setTrackerUrl'," + jsTrackingString(base+"/matomo.php") + "]);_paq.push(['setSiteId'," + jsTrackingString(cfg.ID) + "]);var g=document.createElement('script');g.async=true;g.src=" + jsTrackingString(base+"/matomo.js") + ";document.head.appendChild(g);"
		tracker.scriptSources = trackingURLSource(cfg.URL)
		tracker.connectSources = trackingURLSource(cfg.URL)
	case "owa":
		tracker.body = "var owa_baseUrl=" + jsTrackingString(base+"/") + ";var owa_cmds=window.owa_cmds=window.owa_cmds||[];owa_cmds.push(['setSiteId'," + jsTrackingString(cfg.ID) + "]);owa_cmds.push(['trackPageView']);owa_cmds.push(['trackClicks']);var o=document.createElement('script');o.async=true;o.src=owa_baseUrl+'modules/base/js/owa.tracker-combined-min.js';document.head.appendChild(o);"
		tracker.scriptSources = trackingURLSource(cfg.URL)
		tracker.connectSources = trackingURLSource(cfg.URL)
	case "fathom":
		src := "https://cdn.usefathom.com/script.js"
		if cfg.URL != "" {
			src = base + "/tracker.js"
		}
		tracker.tags = template.HTML(`<script defer src="` + html.EscapeString(src) + `" data-site="` + id + `"></script>`)
		tracker.scriptSources = []string{trackingOrigin(src)}
		tracker.connectSources = []string{trackingOrigin(src)}
	case "plausible":
		src := "https://plausible.io/js/script.js"
		if cfg.URL != "" {
			src = base + "/js/script.js"
		}
		tracker.tags = template.HTML(`<script defer data-domain="` + id + `" src="` + html.EscapeString(src) + `"></script>`)
		tracker.scriptSources = []string{trackingOrigin(src)}
		tracker.connectSources = []string{trackingOrigin(src)}
	case "umami":
		src := base + "/script.js"
		tracker.tags = template.HTML(`<script defer src="` + html.EscapeString(src) + `" data-website-id="` + id + `"></script>`)
		tracker.scriptSources = trackingURLSource(cfg.URL)
		tracker.connectSources = trackingURLSource(cfg.URL)
	case "simple":
		src := "https://scripts.simpleanalyticscdn.com/latest.js"
		tracker.tags = template.HTML(`<script async defer src="` + src + `"></script>`)
		tracker.noscript = template.HTML(`<noscript><img src="https://queue.simpleanalyticscdn.com/noscript.gif" alt="" referrerpolicy="no-referrer-when-downgrade" /></noscript>`)
		tracker.scriptSources = []string{"https://scripts.simpleanalyticscdn.com"}
		tracker.connectSources = []string{"https://scripts.simpleanalyticscdn.com"}
		tracker.imageSources = []string{"https://queue.simpleanalyticscdn.com"}
	case "cloudflare":
		src := "https://static.cloudflareinsights.com/beacon.min.js"
		beacon, _ := json.Marshal(map[string]string{"token": cfg.ID})
		tracker.tags = template.HTML(`<script defer src="` + src + `" data-cf-beacon='` + html.EscapeString(string(beacon)) + `'></script>`)
		tracker.scriptSources = []string{"https://static.cloudflareinsights.com"}
		tracker.connectSources = []string{"https://cloudflareinsights.com"}
	case "", "none":
		return analyticsTracker{}, false
	default:
		return analyticsTracker{}, false
	}
	if tracker.body != "" {
		tracker.tags += template.HTML(`<script async src="` + html.EscapeString(scriptPath) + `"></script>`)
	}
	return tracker, true
}

func jsTrackingString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func trackingURLSource(raw string) []string {
	origin := trackingOrigin(raw)
	if origin == "" {
		return nil
	}
	return []string{origin}
}

func trackingOrigin(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (s *Server) handleTrackingScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	cfg := s.configSnapshot()
	if !analyticsAllowed(r, cfg) {
		http.NotFound(w, r)
		return
	}
	tracker, ok := analyticsTrackerFor(cfg.Server.Tracking, requestPath(r, "/server/tracking.js"))
	if !ok || tracker.body == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, tracker.body)
}
