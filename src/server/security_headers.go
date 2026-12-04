package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apimgr/zipcodes/src/common/requestid"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/mode"
	"github.com/go-chi/chi/v5/middleware"
)

type reportingEndpoint struct {
	URL string `json:"url"`
}

type reportingGroup struct {
	Group     string              `json:"group"`
	MaxAge    int                 `json:"max_age"`
	Endpoints []reportingEndpoint `json:"endpoints"`
}

type cspNonceContextKey struct{}

var requestIDFallbackSequence atomic.Uint64

// ApplySecurityHeaders sets the standard browser security and reporting headers.
// It returns the request ID placed in the response header.
func ApplySecurityHeaders(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, apiVersion string) string {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if apiVersion == "" {
		apiVersion = cfg.Server.APIVersion
	}
	if apiVersion == "" {
		apiVersion = "v1"
	}
	headers := cfg.Web.Headers
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-XSS-Protection", "1; mode=block")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("X-Permitted-Cross-Domain-Policies", headers.CrossDomainPolicies)
	if headers.CrossDomainPolicies == "" {
		w.Header().Set("X-Permitted-Cross-Domain-Policies", "none")
	}
	if headers.OriginAgentCluster {
		w.Header().Set("Origin-Agent-Cluster", "?1")
	}
	w.Header().Set("Cross-Origin-Opener-Policy", orDefault(headers.COOP, "unsafe-none"))
	w.Header().Set("Cross-Origin-Embedder-Policy", orDefault(headers.COEP, "unsafe-none"))
	w.Header().Set("Cross-Origin-Resource-Policy", orDefault(headers.CORP, "cross-origin"))
	w.Header().Set("Permissions-Policy", projectPermissionsPolicy())
	if headers.DNSPrefetchControl != "" {
		w.Header().Set("X-DNS-Prefetch-Control", headers.DNSPrefetchControl)
	}
	if r != nil && cfg.Server.SSL.Enabled && cfg.Web.HSTS.Enabled && requestIsHTTPS(r) && !isOverlayHost(r) && cfg.Web.HSTS.MaxAgeSeconds > 0 {
		hsts := fmt.Sprintf("max-age=%d", cfg.Web.HSTS.MaxAgeSeconds)
		if cfg.Web.HSTS.IncludeSubdomains {
			hsts += "; includeSubDomains"
		}
		if cfg.Web.HSTS.Preload {
			hsts += "; preload"
		}
		w.Header().Set("Strict-Transport-Security", hsts)
	}
	applyReportingHeaders(w, r, cfg, apiVersion)
	applyContentSecurityPolicy(w, r, cfg, apiVersion)
	requestID := ensureRequestID(w, r)
	if r != nil {
		r.Header.Set("X-Request-ID", requestID)
	}
	return requestID
}

func (s *Server) setClearSiteData(w http.ResponseWriter, tokenRevocation bool) {
	if s == nil || w == nil {
		return
	}
	clear := s.configSnapshot().Web.Headers.ClearSiteData
	if tokenRevocation && !clear.OnTokenRevocation || !tokenRevocation && !clear.OnConsentWithdrawal {
		return
	}
	value := `"cache", "storage"`
	if tokenRevocation && clear.ExecutionContexts {
		value += `, "executionContexts"`
	}
	w.Header().Set("Clear-Site-Data", value)
}

func ensureRequestID(w http.ResponseWriter, r *http.Request) string {
	requestID := strings.TrimSpace(w.Header().Get("X-Request-ID"))
	if !validRequestUUID(requestID) {
		requestID = resolveRequestID(r)
	}
	w.Header().Set("X-Request-ID", requestID)
	return requestID
}

func resolveRequestID(r *http.Request) string {
	if r != nil {
		for _, name := range []string{"X-Request-ID", "X-Correlation-ID", "X-Trace-ID"} {
			candidate := strings.TrimSpace(r.Header.Get(name))
			if candidate == "" {
				continue
			}
			if validRequestUUID(candidate) {
				return candidate
			}
			log.Printf("WARN invalid request ID header; generating a new UUID")
		}
		if requestID := strings.TrimSpace(middleware.GetReqID(r.Context())); validRequestUUID(requestID) {
			return requestID
		}
	}
	return generateRequestUUID()
}

func validRequestUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || value[14] != '4' {
		return false
	}
	variant := strings.ToLower(value[19:20])
	if variant != "8" && variant != "9" && variant != "a" && variant != "b" {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'f', char >= 'A' && char <= 'F':
		default:
			return false
		}
	}
	return true
}

func generateRequestUUID() string {
	return generateRequestUUIDFrom(rand.Reader)
}

func generateRequestUUIDFrom(source io.Reader) string {
	var value [16]byte
	if _, err := io.ReadFull(source, value[:]); err != nil {
		log.Printf("WARN secure randomness unavailable for request ID; using process-unique fallback")
		binary.BigEndian.PutUint64(value[:8], uint64(time.Now().UnixNano()))
		sequence := requestIDFallbackSequence.Add(1) & ((uint64(1) << 62) - 1)
		binary.BigEndian.PutUint64(value[8:], sequence)
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

func applyReportingHeaders(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, apiVersion string) {
	host := reportingHost(r)
	if host == "" {
		return
	}
	base := "https://" + host + "/api/" + apiVersion + "/server/reports/"
	defaultURL, nelURL := base+"default", base+"nel"
	w.Header().Set("Reporting-Endpoints", fmt.Sprintf(`default="%s", nel="%s"`, defaultURL, nelURL))
	defaultGroup, defaultErr := json.Marshal(reportingGroup{Group: "default", MaxAge: 10886400, Endpoints: []reportingEndpoint{{URL: defaultURL}}})
	nelGroup, nelErr := json.Marshal(reportingGroup{Group: "nel", MaxAge: 10886400, Endpoints: []reportingEndpoint{{URL: nelURL}}})
	if defaultErr == nil && nelErr == nil {
		w.Header().Set("Report-To", string(defaultGroup)+", "+string(nelGroup))
	}
	if cfg.Web.Headers.NEL.Enabled {
		payload := map[string]any{"report_to": "nel", "max_age": cfg.Web.Headers.NEL.MaxAgeSeconds, "failure_fraction": cfg.Web.Headers.NEL.SampleRate}
		if cfg.Web.Headers.NEL.IncludeSubdomains {
			payload["include_subdomains"] = true
		}
		encoded, marshalErr := json.Marshal(payload)
		if marshalErr == nil {
			w.Header().Set("NEL", string(encoded))
		}
	}
}

func reportingHost(r *http.Request) string {
	_, host, _ := sURLVars(r)
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.To4() == nil {
		return "[" + ip.String() + "]"
	}
	return host
}

func applyContentSecurityPolicy(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, apiVersion string) {
	policy := cfg.Web.CSP
	if !policy.Enabled {
		return
	}
	resolvedOrigins := []string{}
	if r != nil {
		corsOrigins, disabled := (&Server{config: cfg}).resolvedCORSOrigins(r)
		if !disabled {
			for _, origin := range corsOrigins {
				if origin != "*" && validCSPOrigin(origin) {
					resolvedOrigins = append(resolvedOrigins, origin)
				}
			}
		}
		// CORS resolves trusted proxy hosts against server state before this
		// middleware runs; reuse its validated per-request decision for CSP.
		if origin := strings.TrimSpace(w.Header().Get("Access-Control-Allow-Origin")); origin != "" && origin != "*" && validCSPOrigin(origin) {
			resolvedOrigins = appendUnique(resolvedOrigins, origin)
		}
	}
	sources := map[string][]string{
		"default-src":     {"'self'"},
		"script-src":      {"'self'"},
		"style-src":       {"'self'", "'unsafe-inline'"},
		"img-src":         {"'self'", "data:", "blob:", "https:"},
		"font-src":        {"'self'", "data:", "https:"},
		"connect-src":     append([]string{"'self'"}, resolvedOrigins...),
		"media-src":       {"'self'", "blob:"},
		"worker-src":      {"'self'", "blob:"},
		"manifest-src":    {"'self'"},
		"frame-src":       {"'self'"},
		"frame-ancestors": append([]string{"'self'"}, resolvedOrigins...),
		"base-uri":        {"'self'"},
		"form-action":     append([]string{"'self'"}, resolvedOrigins...),
		"object-src":      {"'none'"},
	}
	extra := map[string]string{
		"default-src": policy.DefaultSrcExtra, "script-src": policy.ScriptSrcExtra, "style-src": policy.StyleSrcExtra,
		"img-src": policy.ImgSrcExtra, "font-src": policy.FontSrcExtra,
		"connect-src": policy.ConnectSrcExtra, "media-src": policy.MediaSrcExtra,
		"worker-src": policy.WorkerSrcExtra, "manifest-src": policy.ManifestSrcExtra,
		"frame-src": policy.FrameSrcExtra, "frame-ancestors": policy.FrameAncestorsExtra,
		"base-uri": policy.BaseURISrcExtra, "form-action": policy.FormActionExtra,
		"object-src": policy.ObjectSrcExtra,
	}
	overrides := map[string]string{
		"default-src": policy.DefaultSrcOverride, "script-src": policy.ScriptSrcOverride, "style-src": policy.StyleSrcOverride,
		"img-src": policy.ImgSrcOverride, "font-src": policy.FontSrcOverride,
		"connect-src": policy.ConnectSrcOverride, "media-src": policy.MediaSrcOverride,
		"worker-src": policy.WorkerSrcOverride, "manifest-src": policy.ManifestSrcOverride,
		"frame-src": policy.FrameSrcOverride, "frame-ancestors": policy.FrameAncestorsOverride,
		"base-uri": policy.BaseURIOverride, "form-action": policy.FormActionOverride,
		"object-src": policy.ObjectSrcOverride,
	}
	provider := strings.ToLower(strings.TrimSpace(cfg.Server.Pages.Contact.Captcha))
	if r != nil && !isOverlayHost(r) {
		switch provider {
		case "recaptcha":
			sources["script-src"] = append(sources["script-src"], "https://www.google.com/recaptcha/", "https://www.gstatic.com/recaptcha/")
			sources["connect-src"] = append(sources["connect-src"], "https://www.google.com/recaptcha/")
			sources["frame-src"] = append(sources["frame-src"], "https://www.google.com/recaptcha/")
		case "hcaptcha":
			sources["script-src"] = append(sources["script-src"], "https://js.hcaptcha.com", "https://hcaptcha.com", "https://*.hcaptcha.com")
			sources["connect-src"] = append(sources["connect-src"], "https://hcaptcha.com", "https://*.hcaptcha.com")
			sources["frame-src"] = append(sources["frame-src"], "https://hcaptcha.com", "https://*.hcaptcha.com")
		}
	}
	for directive, values := range sources {
		if override := strings.TrimSpace(overrides[directive]); override != "" {
			sources[directive] = strings.Fields(strings.ReplaceAll(override, "{request_nonce}", cspNonceFromRequest(r)))
			continue
		}
		if value := strings.TrimSpace(extra[directive]); value != "" {
			sources[directive] = append(values, strings.Fields(value)...)
		}
	}
	if analyticsAllowed(r, cfg) {
		if tracker, ok := analyticsTrackerFor(cfg.Server.Tracking, requestPath(r, "/server/tracking.js")); ok {
			for _, source := range tracker.scriptSources {
				sources["script-src"] = appendUnique(sources["script-src"], source)
			}
			for _, source := range tracker.connectSources {
				sources["connect-src"] = appendUnique(sources["connect-src"], source)
			}
			for _, source := range tracker.imageSources {
				sources["img-src"] = appendUnique(sources["img-src"], source)
			}
		}
	}
	directives := []string{"default-src", "script-src", "style-src", "img-src", "font-src", "connect-src", "media-src", "worker-src", "manifest-src", "frame-src", "frame-ancestors", "base-uri", "form-action", "object-src"}
	parts := make([]string, 0, len(directives)+3)
	for _, directive := range directives {
		parts = append(parts, directive+" "+strings.Join(dedupeStrings(sources[directive]), " "))
	}
	if r != nil && requestIsHTTPS(r) && !isOverlayHost(r) {
		parts = append(parts, "upgrade-insecure-requests")
	}
	if policy.ReportsEnabled && cspReportSampled(policy.ReportsSampleRate) {
		parts = append(parts, "report-to default", "report-uri /api/"+apiVersion+"/server/reports/csp")
	}
	name := "Content-Security-Policy"
	appMode := mode.GetAppModeString()
	if policy.Mode == "report-only" || (policy.Mode == "" && (strings.HasPrefix(appMode, "development") || strings.HasPrefix(appMode, "debug") || strings.Contains(appMode, "[debugging]"))) {
		name = "Content-Security-Policy-Report-Only"
	}
	w.Header().Set(name, strings.Join(parts, "; "))
}

func cspReportSampled(sampleRate float64) bool {
	if sampleRate <= 0 {
		return false
	}
	if sampleRate >= 1 {
		return true
	}
	var sample [8]byte
	if _, err := rand.Read(sample[:]); err != nil {
		return false
	}
	value := uint64(sample[0])<<56 | uint64(sample[1])<<48 | uint64(sample[2])<<40 | uint64(sample[3])<<32 |
		uint64(sample[4])<<24 | uint64(sample[5])<<16 | uint64(sample[6])<<8 | uint64(sample[7])
	return float64(value)/float64(^uint64(0)) < sampleRate
}

func validCSPOrigin(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" && !strings.ContainsAny(raw, "'\";")
}

func projectPermissionsPolicy() string {
	return "accelerometer=(), autoplay=(self), camera=(), display-capture=(), encrypted-media=(self), fullscreen=(self), geolocation=(), gyroscope=(), hid=(), idle-detection=(), magnetometer=(), microphone=(), midi=(), payment=(self), picture-in-picture=(self), publickey-credentials-get=(self), screen-wake-lock=(), serial=(), storage-access=(self), usb=(), xr-spatial-tracking=()"
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func orDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func isOverlayHost(r *http.Request) bool {
	if r == nil {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p") || isTorRequest(r)
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.configSnapshot()
		r = requestWithCSPNonce(r, cfg)
		requestID := ApplySecurityHeaders(w, r, cfg, cfg.Server.APIVersion)
		r = r.WithContext(requestid.WithContext(r.Context(), requestID))
		next.ServeHTTP(w, r)
	})
}

func requestWithCSPNonce(r *http.Request, cfg *config.ServerConfig) *http.Request {
	if r == nil || cfg == nil || !cspNonceConfigured(cfg) || cspNonceFromRequest(r) != "" {
		return r
	}
	var value [24]byte
	if _, err := rand.Read(value[:]); err != nil {
		log.Printf("WARN could not generate CSP nonce; nonce-based inline content will be blocked")
		return r
	}
	nonce := base64.RawURLEncoding.EncodeToString(value[:])
	return r.WithContext(context.WithValue(r.Context(), cspNonceContextKey{}, nonce))
}

func cspNonceConfigured(cfg *config.ServerConfig) bool {
	if cfg == nil || !cfg.Web.CSP.Enabled {
		return false
	}
	return strings.Contains(cfg.Web.CSP.ScriptSrcOverride, "{request_nonce}") || strings.Contains(cfg.Web.CSP.StyleSrcOverride, "{request_nonce}")
}

func cspNonceFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	nonce, _ := r.Context().Value(cspNonceContextKey{}).(string)
	return nonce
}
