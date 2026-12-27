package server

import (
	"encoding/json"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/go-chi/chi/v5"
)

const browserReportBodyLimit = 64 << 10

var browserReportNames = map[string]struct{}{
	"csp": {}, "nel": {}, "default": {}, "deprecation": {}, "intervention": {}, "crash": {}, "error": {},
}

func (s *Server) handleBrowserReport(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	lang := i18n.FromContext(r.Context())
	if _, ok := browserReportNames[name]; !ok {
		respondJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": i18n.T(lang, "errors.not_found", nil), "details": map[string]any{}})
		return
	}
	current := s.configSnapshot()
	defaults := config.DefaultConfig().Web.Reports
	minuteLimit := current.Web.Reports.RateLimitPerMinute
	if minuteLimit <= 0 {
		minuteLimit = defaults.RateLimitPerMinute
	}
	burstLimit := current.Web.Reports.RateLimitPerIPBurst
	if burstLimit <= 0 {
		burstLimit = defaults.RateLimitPerIPBurst
	}
	identity := browserReportRateLimitIdentity(requestIP(r.RemoteAddr))
	now := time.Now()
	wait, rateErr := s.cacheCounters.consumeTokenBucket(s.db, identity, "reports", burstLimit, float64(minuteLimit), now)
	if rateErr != nil {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
		return
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait.Seconds()+0.999))))
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	validMediaType := false
	switch name {
	case "csp":
		validMediaType = mediaType == "application/csp-report" || mediaType == "application/reports+json"
	case "error":
		validMediaType = mediaType == "application/json"
	default:
		validMediaType = mediaType == "application/reports+json"
	}
	if err != nil || !validMediaType {
		respondJSON(w, http.StatusUnsupportedMediaType, map[string]any{"ok": false, "error": "UNSUPPORTED_MEDIA_TYPE", "message": i18n.T(lang, "errors.unsupported_media_type", nil), "details": map[string]any{}})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, browserReportBodyLimit))
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var payload json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil || !validBrowserReportPayload(name, payload, mediaType) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if s.db != nil {
		violations, otherCount := browserReportAuditSummary(name, payload, mediaType)
		violations = sampleCSPViolations(violations, current.Web.CSP.ReportsSampleRate, cspReportSampled)
		for _, violation := range violations {
			if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "security.csp_violation", auditRequestSource(r), requestIP(r.RemoteAddr), "", "endpoint", r.URL.Path, map[string]any{"blocked_uri": violation.BlockedURI, "violated_directive": violation.ViolatedDirective}, true); err != nil {
				log.Printf("WARN could not record browser security report")
			}
		}
		if otherCount > 0 {
			if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "security.browser_report", auditRequestSource(r), requestIP(r.RemoteAddr), "", "endpoint", r.URL.Path, map[string]any{"name": name, "media_type": mediaType, "report_count": otherCount}, true); err != nil {
				log.Printf("WARN could not record browser security report")
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func sampleCSPViolations(violations []sanitizedCSPViolation, sampleRate float64, shouldStore func(float64) bool) []sanitizedCSPViolation {
	if sampleRate <= 0 {
		return nil
	}
	if sampleRate >= 1 {
		return violations
	}
	if shouldStore == nil {
		return nil
	}
	selected := make([]sanitizedCSPViolation, 0, len(violations))
	for _, violation := range violations {
		if shouldStore(sampleRate) {
			selected = append(selected, violation)
		}
	}
	return selected
}

func browserReportRateLimitIdentity(clientIP string) string {
	return "browser-report-ip:" + clientIP
}

func validBrowserReportPayload(name string, payload json.RawMessage, mediaType string) bool {
	trimmed := strings.TrimSpace(string(payload))
	if len(trimmed) == 0 {
		return false
	}
	if mediaType == "application/json" {
		if name != "error" || trimmed[0] != '{' {
			return false
		}
		var report map[string]json.RawMessage
		return json.Unmarshal(payload, &report) == nil && report != nil
	}
	if mediaType == "application/csp-report" {
		if trimmed[0] != '{' {
			return false
		}
		var report struct {
			CSPReport map[string]json.RawMessage `json:"csp-report"`
		}
		return json.Unmarshal(payload, &report) == nil && report.CSPReport != nil
	}
	if trimmed[0] != '[' {
		return false
	}
	var reports []struct {
		Type string                     `json:"type"`
		Body map[string]json.RawMessage `json:"body"`
	}
	if json.Unmarshal(payload, &reports) != nil {
		return false
	}
	for _, report := range reports {
		if strings.TrimSpace(report.Type) == "" || report.Body == nil {
			return false
		}
		if name == "csp" && report.Type != "csp-violation" {
			return false
		}
		if name == "nel" && report.Type != "network-error" {
			return false
		}
	}
	return true
}

func browserReportIsCSP(name string, payload json.RawMessage, mediaType string) bool {
	if name == "csp" {
		return true
	}
	if mediaType != "application/reports+json" {
		return false
	}
	var reports []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &reports) != nil {
		return false
	}
	for _, report := range reports {
		if report.Type == "csp-violation" {
			return true
		}
	}
	return false
}

type sanitizedCSPViolation struct {
	BlockedURI        string
	ViolatedDirective string
}

func browserReportAuditSummary(name string, payload json.RawMessage, mediaType string) ([]sanitizedCSPViolation, int) {
	if name == "csp" {
		blockedURI, directive := cspReportFields(payload, mediaType)
		return []sanitizedCSPViolation{{BlockedURI: blockedURI, ViolatedDirective: directive}}, 0
	}
	if mediaType != "application/reports+json" {
		return nil, browserReportCount(payload)
	}
	var reports []struct {
		Type string         `json:"type"`
		Body map[string]any `json:"body"`
	}
	if json.Unmarshal(payload, &reports) != nil {
		return nil, 0
	}
	var violations []sanitizedCSPViolation
	otherCount := 0
	for _, report := range reports {
		if report.Type != "csp-violation" {
			otherCount++
			continue
		}
		violations = append(violations, sanitizedCSPViolation{
			BlockedURI:        safeReportValue(report.Body, "blockedURL", true),
			ViolatedDirective: safeReportValue(report.Body, "effectiveDirective", false),
		})
	}
	return violations, otherCount
}

func browserReportCount(payload json.RawMessage) int {
	if len(payload) > 0 && payload[0] == '[' {
		var reports []json.RawMessage
		if json.Unmarshal(payload, &reports) == nil {
			return len(reports)
		}
	}
	return 1
}

func cspReportFields(payload json.RawMessage, mediaType string) (string, string) {
	var report map[string]any
	if mediaType == "application/csp-report" {
		var legacy struct {
			Report map[string]any `json:"csp-report"`
		}
		if json.Unmarshal(payload, &legacy) == nil {
			report = legacy.Report
		}
	} else {
		var reports []struct {
			Type string         `json:"type"`
			Body map[string]any `json:"body"`
		}
		if json.Unmarshal(payload, &reports) == nil {
			for _, item := range reports {
				if item.Type == "csp-violation" {
					report = item.Body
					break
				}
			}
		}
	}
	blockedURI := safeReportValue(report, "blocked-uri", true)
	if blockedURI == "" {
		blockedURI = safeReportValue(report, "blockedURL", true)
	}
	violatedDirective := safeReportValue(report, "violated-directive", false)
	if violatedDirective == "" {
		violatedDirective = safeReportValue(report, "effectiveDirective", false)
	}
	return blockedURI, violatedDirective
}

func safeReportValue(report map[string]any, key string, isURL bool) string {
	value, _ := report[key].(string)
	value = strings.TrimSpace(value)
	if isURL {
		return sanitizeCSPBlockedURI(value)
	}
	if !isCSPDirectiveToken(value) {
		return ""
	}
	return value
}

func sanitizeCSPBlockedURI(value string) string {
	if value == "" {
		return ""
	}
	lowerValue := strings.ToLower(value)
	switch lowerValue {
	case "inline":
		return "inline"
	case "eval", "wasm-eval":
		return "eval"
	}
	if strings.HasPrefix(lowerValue, "data:") {
		return "data:"
	}
	if strings.HasPrefix(lowerValue, "blob:") {
		return "blob:"
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "other"
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "file":
		return "[redacted]"
	case "http", "https":
		host := parsed.Hostname()
		if host == "" {
			return "other"
		}
		if ip := net.ParseIP(host); ip != nil && !isPublicCountryAddress(ip) {
			return "[redacted]"
		}
		host = strings.ToLower(host)
		port := parsed.Port()
		if port != "" {
			number, parseErr := strconv.Atoi(port)
			if parseErr != nil || number < 1 || number > 65535 {
				return "other"
			}
			if scheme == "http" && number == 80 || scheme == "https" && number == 443 {
				port = ""
			}
		}
		authority := host
		if strings.Contains(host, ":") {
			authority = "[" + host + "]"
		}
		if port != "" {
			authority = net.JoinHostPort(host, port)
		}
		return scheme + "://" + authority
	case "":
		if filepath.IsAbs(parsed.Path) || isWindowsAbsolutePath(value) {
			return "[redacted]"
		}
	}
	return "other"
}

func isWindowsAbsolutePath(value string) bool {
	return len(value) >= 3 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':' && (value[2] == '\\' || value[2] == '/')
}

func isCSPDirectiveToken(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || index > 0 && (char >= '0' && char <= '9' || char == '-') {
			continue
		}
		return false
	}
	return true
}
