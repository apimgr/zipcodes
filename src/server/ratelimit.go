package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/server/metrics"
)

const (
	requestFloodMultiplier     = 10
	requestFloodWindow         = time.Minute
	requestFloodBlockDuration  = time.Hour
	tokenAbuseThrottleDuration = 15 * time.Minute
	tokenAbuseAlertInterval    = time.Hour
)

type authenticationRateLimitError struct {
	retryAfter  time.Duration
	unavailable bool
}

func (e *authenticationRateLimitError) Error() string {
	if e.unavailable {
		return "failed-authentication rate-limit counters are unavailable"
	}
	return "failed-authentication rate limit exceeded"
}

func writeAuthenticationRateLimitError(w http.ResponseWriter, r *http.Request, err error) bool {
	var limitErr *authenticationRateLimitError
	if !errors.As(err, &limitErr) {
		return false
	}
	if limitErr.unavailable {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
		return true
	}
	writeRateLimited(w, r, limitErr.retryAfter)
	return true
}

func (s *Server) writeAuthRateLimitError(w http.ResponseWriter, r *http.Request, err error) bool {
	var limitErr *authenticationRateLimitError
	if !errors.As(err, &limitErr) {
		return false
	}
	if limitErr.unavailable {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
		return true
	}
	s.writeRateLimitResponse(w, r, limitErr.retryAfter)
	return true
}

func failedAuthenticationTokenPrefix(raw string) (string, bool) {
	if len(raw) != 36 || !strings.HasPrefix(raw, "own_") {
		return "", false
	}
	for _, char := range raw[4:] {
		if (char < '0' || char > '9') && (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') {
			return "", false
		}
	}
	return raw[:8], true
}

func rateLimitMiddleware(db *database.DB, caches ...*rateCache) func(http.Handler) http.Handler {
	var cache *rateCache
	if len(caches) > 0 {
		cache = caches[0]
	}
	return rateLimitMiddlewareWithAlert(db, cache, nil)
}

func rateLimitMiddlewareWithAlert(db *database.DB, cache *rateCache, alert func(string, string)) func(http.Handler) http.Handler {
	return rateLimitMiddlewareWithAlertAndWriter(db, cache, alert, writeRateLimited)
}

func rateLimitMiddlewareWithAlertAndWriter(db *database.DB, cache *rateCache, alert func(string, string), writeLimited func(http.ResponseWriter, *http.Request, time.Duration)) func(http.Handler) http.Handler {
	if cache == nil {
		cache = newRateCache()
	}
	if writeLimited == nil {
		writeLimited = writeRateLimited
	}
	var alertMu sync.Mutex
	alertUntil := make(map[string]time.Time)
	notifyAbuse := func(address, details string) {
		if alert == nil {
			return
		}
		now := time.Now()
		cooldown := time.Minute
		alertKey := address
		if strings.HasPrefix(details, "token-scoped API abuse") {
			alertKey = details
		} else {
			cooldown = requestFloodWindow
		}
		alertMu.Lock()
		if until := alertUntil[alertKey]; now.Before(until) {
			alertMu.Unlock()
			return
		}
		if len(alertUntil) >= 4096 {
			for ip, until := range alertUntil {
				if !now.Before(until) {
					delete(alertUntil, ip)
				}
			}
			if len(alertUntil) >= 4096 {
				alertUntil = make(map[string]time.Time)
			}
		}
		alertUntil[alertKey] = now.Add(cooldown)
		alertMu.Unlock()
		alert(address, details)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requestIsAllowlisted(r) {
				next.ServeHTTP(w, r)
				return
			}
			currentConfig := config.Get()
			cfg := currentConfig.Server.RateLimit
			class := "read"
			limit := cfg.Read
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				class, limit = "write", cfg.Write
			}
			if isHealthPath(r.URL.Path) {
				class, limit = "health", cfg.Health
			}
			if limit.Requests <= 0 || limit.Window <= 0 {
				limit = config.DefaultConfig().Server.RateLimit.Read
			}
			now := time.Now()
			identity := rateLimitIdentity(db, currentConfig, r)
			clientAddress := rateLimitClientAddress(r)
			auditIP := auditNetworkActorIP(currentConfig.Server.Compliance.PCIDSS, clientAddress)
			ipFlooded := blockRequestFlood(db, currentConfig, r, class, limit, now, notifyAbuse)
			wait, tokenAbuseDetected, tokenAbuseErr := consumeTokenAbuse(db, identity, class, limit, now)
			if tokenAbuseErr != nil && !ipFlooded {
				writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
				return
			}
			if tokenAbuseDetected {
				metrics.RateLimitRequests.WithLabelValues("api_abuse", "limited").Inc()
				metrics.RateLimitBlocked.WithLabelValues("api_abuse").Inc()
				reportKey := tokenAbuseReportKey(identity)
				report, err := reserveTokenAbuseReport(db, identity, now)
				if err != nil {
					log.Printf("WARN could not reserve token-abuse alert")
				} else if report {
					if err := db.RecordAuditEventFromSourceWithUserAgent("security", "abuse.api_abuse", auditRequestSource(r), auditIP, r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"limit": "api_abuse", "class": class, "scope": "token"}, false); err != nil {
						log.Printf("WARN could not record token-abuse audit event")
					}
					notifyAbuse(clientAddress, "token-scoped API abuse; reference "+reportKey)
				}
			}
			if ipFlooded {
				writeRequestLimitError(w, r, http.StatusForbidden, "FORBIDDEN", "web.error.request_blocked_message")
				return
			}
			if tokenAbuseErr != nil {
				writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
				return
			}
			if tokenAbuseDetected {
				writeLimited(w, r, wait)
				return
			}
			ipKey := "ip:" + requestIP(r.RemoteAddr)
			if isI2PBackendRequest(r) {
				ipKey = "i2p"
			}
			if cfg.AuthFailures.Requests > 0 && cfg.AuthFailures.Window > 0 {
				wait, err := cache.check(db, ipKey, "auth_failures", cfg.AuthFailures.Requests, time.Duration(cfg.AuthFailures.Window)*time.Second, time.Now())
				if err != nil {
					writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
					return
				}
				if wait > 0 {
					metrics.RateLimitRequests.WithLabelValues("auth_failures", "limited").Inc()
					metrics.RateLimitBlocked.WithLabelValues("auth_failures").Inc()
					writeLimited(w, r, wait)
					return
				}
			}
			clientKey := identity
			wait, err := cache.consume(db, clientKey, class, limit.Requests, time.Duration(limit.Window)*time.Second, time.Now())
			limitName := "per_ip"
			if cfg.GlobalBurst > 0 {
				globalWait, globalErr := cache.consume(db, clientKey, "global", cfg.GlobalBurst, time.Minute, time.Now())
				if err == nil {
					err = globalErr
				}
				if globalErr == nil && globalWait > 0 {
					if globalWait > wait {
						wait = globalWait
						limitName = "global"
					}
				} else if globalErr == nil {
					metrics.RateLimitRequests.WithLabelValues("global", "allowed").Inc()
				}
			}
			if err != nil {
				writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
				return
			}
			if wait > 0 {
				metrics.RateLimitRequests.WithLabelValues(limitName, "limited").Inc()
				metrics.RateLimitBlocked.WithLabelValues(limitName).Inc()
				warnSecurityAuditFailure("rate-limit hit", db.RecordRateLimitHit(class, auditIP))
				if err := db.RecordAuditEventFromSourceWithUserAgent("security", "security.rate_limit_exceeded", auditRequestSource(r), auditIP, r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"limit": limitName, "class": class}, false); err != nil {
					log.Printf("WARN could not record rate-limit audit event")
				}
				writeLimited(w, r, wait)
				return
			}
			metrics.RateLimitRequests.WithLabelValues("per_ip", "allowed").Inc()
			next.ServeHTTP(w, r)
		})
	}
}

func consumeTokenAbuse(db *database.DB, identity, class string, limit config.RateLimitRule, now time.Time) (time.Duration, bool, error) {
	if db == nil || !strings.HasPrefix(identity, "token:") || limit.Requests <= 0 {
		return 0, false, nil
	}
	throttleWait, err := db.CheckRateLimit(identity, "api_abuse:throttle", 1, tokenAbuseThrottleDuration, now)
	if err != nil {
		return 0, false, err
	}
	if throttleWait > 0 {
		return throttleWait, true, nil
	}
	threshold := abuseThreshold(normalizedClassRequests(limit, requestFloodWindow), requestFloodMultiplier)
	wait, err := db.ConsumeRateLimit(identity, "api_abuse:"+class, threshold, requestFloodWindow, now)
	if err != nil || wait <= 0 {
		return wait, wait > 0, err
	}
	throttleWait, err = db.ConsumeRateLimit(identity, "api_abuse:throttle", 1, tokenAbuseThrottleDuration, now)
	if err != nil {
		return 0, false, err
	}
	if throttleWait > 0 {
		return throttleWait, true, nil
	}
	return tokenAbuseThrottleDuration, true, nil
}

func abuseThreshold(requests, multiplier int) int {
	if requests <= 0 || multiplier <= 0 {
		return 0
	}
	maximum := int(^uint(0) >> 1)
	if requests > maximum/multiplier {
		return maximum
	}
	return requests * multiplier
}

func normalizedClassRequests(limit config.RateLimitRule, window time.Duration) int {
	if limit.Requests <= 0 || limit.Window <= 0 || window <= 0 {
		return 0
	}
	maximum := int(^uint(0) >> 1)
	requestCount := int64(limit.Requests)
	windowSeconds := int64(limit.Window)
	windowTarget := int64(window / time.Second)
	if windowTarget <= 0 || requestCount > int64(maximum)/windowTarget {
		return maximum
	}
	numerator := requestCount * windowTarget
	normalized := numerator / windowSeconds
	if numerator%windowSeconds != 0 {
		normalized++
	}
	if normalized > int64(maximum) {
		return maximum
	}
	return int(normalized)
}

func tokenAbuseReportKey(identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return "token:" + hex.EncodeToString(digest[:8])
}

func reserveTokenAbuseReport(db *database.DB, identity string, now time.Time) (bool, error) {
	if db == nil || !strings.HasPrefix(identity, "token:") {
		return false, errors.New("token-abuse alert database unavailable")
	}
	refillPerMinute := float64(time.Minute) / float64(tokenAbuseAlertInterval)
	wait, err := db.ConsumeRateLimitTokenBucket(identity, "api_abuse:alert", 1, refillPerMinute, now)
	return wait == 0, err
}

func blockRequestFlood(db *database.DB, cfg *config.ServerConfig, r *http.Request, class string, limit config.RateLimitRule, now time.Time, alert func(string, string)) bool {
	if db == nil || cfg == nil || r == nil || requestIsAllowlisted(r) || limit.Requests <= 0 || limit.Window <= 0 {
		return false
	}
	clientIP := requestIP(r.RemoteAddr)
	clientKey := "ip:" + clientIP
	if isI2PBackendRequest(r) {
		clientIP = "i2p"
		clientKey = "i2p"
	}
	threshold := abuseThreshold(normalizedClassRequests(limit, requestFloodWindow), requestFloodMultiplier)
	flooded := false
	if wait, consumeErr := db.ConsumeRateLimit(clientKey, "abuse:"+class, threshold, requestFloodWindow, now); consumeErr == nil && wait > 0 {
		flooded = true
	}
	if cfg.Server.RateLimit.GlobalBurst > 0 {
		globalThreshold := abuseThreshold(cfg.Server.RateLimit.GlobalBurst, requestFloodMultiplier)
		if wait, consumeErr := db.ConsumeRateLimit(clientKey, "abuse:global", globalThreshold, requestFloodWindow, now); consumeErr == nil && wait > 0 {
			flooded = true
		}
	}
	if !flooded {
		return false
	}
	if isI2PBackendRequest(r) {
		if err := db.RecordAuditEventFromSourceWithUserAgent("security", "abuse.request_flood", "i2p", auditNetworkActorIP(cfg.Compliance.PCIDSS, "i2p"), r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"class": class, "duration_seconds": int64(requestFloodBlockDuration.Seconds())}, false); err != nil {
			log.Printf("WARN could not record I2P request-flood audit event")
		}
		if alert != nil {
			alert("i2p", "request flood detected and throttled on I2P")
		}
		return true
	}
	address, err := normalizeBlockAddress(clientIP)
	if err != nil {
		if clientIP == "tor" || strings.HasPrefix(strings.ToLower(clientIP), "tor:") {
			if err := db.RecordAuditEventFromSourceWithUserAgent("security", "security.suspicious_activity", auditRequestSource(r), auditNetworkActorIP(cfg.Compliance.PCIDSS, requestIP(r.RemoteAddr)), r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"activity": "request flood", "action": "throttled"}, false); err != nil {
				log.Printf("WARN could not record Tor request-flood audit event")
			}
			if alert != nil {
				alert("tor", "request flood detected and throttled on Tor")
			}
		}
		return true
	}
	created, err := db.AddTemporaryIPBlock(address, "request flood", now, now.Add(requestFloodBlockDuration))
	if err != nil {
		log.Printf("WARN could not persist request-flood IP block")
		return false
	}
	if created {
		if err := db.RecordAuditEventFromSourceWithUserAgent("security", "abuse.request_flood", auditRequestSource(r), auditNetworkActorIP(cfg.Compliance.PCIDSS, requestIP(r.RemoteAddr)), r.UserAgent(), "ip", address, map[string]any{"class": class, "duration_seconds": int64(requestFloodBlockDuration.Seconds())}, false); err != nil {
			log.Printf("WARN could not record request-flood audit event")
		}
		if err := db.RecordAuditEventFromSourceWithUserAgent("security", "security.ip_blocked", auditRequestSource(r), auditNetworkActorIP(cfg.Compliance.PCIDSS, requestIP(r.RemoteAddr)), r.UserAgent(), "ip", address, map[string]any{"reason": "request flood", "duration_seconds": int64(requestFloodBlockDuration.Seconds())}, false); err != nil {
			log.Printf("WARN could not record IP block audit event")
		}
		log.Printf("WARN security request-flood IP block created")
		if alert != nil {
			alert(address, "IP blocked: request flood blocked for "+requestFloodBlockDuration.String())
		}
	}
	return true
}

func normalizeBlockAddress(address string) (string, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return "", err
	}
	return ip.Unmap().String(), nil
}

func (s *Server) recordFailedAuthentication(r *http.Request, raw string) error {
	cfg := s.configSnapshot()
	if cfg == nil || s.db == nil {
		return &authenticationRateLimitError{unavailable: true}
	}
	rule := cfg.Server.RateLimit.AuthFailures
	key := rateLimitIdentity(s.db, cfg, r)
	window := time.Duration(rule.Window) * time.Second
	now := time.Now()
	wait, err := s.cacheCounters.consume(s.db, key, "auth_failures", rule.Requests, window, now)
	if err != nil {
		log.Printf("WARN failed-authentication rate-limit counter unavailable")
		return &authenticationRateLimitError{unavailable: true}
	}
	metrics.RateLimitRequests.WithLabelValues("auth_failures", "failed").Inc()
	warnSecurityAuditFailure("failed-authentication rate-limit hit", s.db.RecordRateLimitHit("auth_failures", s.auditClientIP(r)))
	if globalWait, globalErr := s.cacheCounters.consume(s.db, "auth-failures:global", "auth_failures_global", rule.GlobalRequests, window, now); globalErr != nil {
		log.Printf("WARN failed-authentication global counter unavailable")
		return &authenticationRateLimitError{unavailable: true}
	} else if globalWait > wait {
		wait = globalWait
	}
	if prefix, validFormat := failedAuthenticationTokenPrefix(raw); validFormat {
		matching, err := s.db.APITokenPrefixExists(prefix)
		if err != nil {
			log.Printf("WARN failed-authentication prefix lookup unavailable")
			return &authenticationRateLimitError{unavailable: true}
		}
		if matching {
			prefixWait, err := s.cacheCounters.consume(s.db, "auth-failures:prefix:"+prefix, "auth_failures_prefix", rule.PrefixRequests, window, now)
			if err != nil {
				log.Printf("WARN failed-authentication prefix counter unavailable")
				return &authenticationRateLimitError{unavailable: true}
			}
			if prefixWait > wait {
				wait = prefixWait
			}
		}
	}
	if wait > 0 {
		metrics.RateLimitBlocked.WithLabelValues("auth_failures").Inc()
		return &authenticationRateLimitError{retryAfter: wait}
	}
	return nil
}

func (s *Server) enforceStrictRateLimit(w http.ResponseWriter, r *http.Request) bool {
	return s.enforceStrictRateLimitWithIdentity(w, r, rateLimitIdentity(s.db, s.configSnapshot(), r))
}

func (s *Server) enforceStrictRateLimitForOwner(w http.ResponseWriter, r *http.Request, ownerID string) bool {
	identity := rateLimitIdentity(s.db, s.configSnapshot(), r)
	if ownerID != "" {
		identity = "owner:" + ownerID
	}
	return s.enforceStrictRateLimitWithIdentity(w, r, identity)
}

func (s *Server) strictOwnerID(r *http.Request, allowCookie bool) string {
	if s.db == nil || r == nil {
		return ""
	}
	raw := ""
	if header := strings.TrimSpace(r.Header.Get("Authorization")); header != "" {
		parts := strings.Fields(header)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			raw = parts[1]
		}
	} else if allowCookie {
		if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
			raw = cookie.Value
		}
	}
	if !strings.HasPrefix(raw, "own_") {
		return ""
	}
	token, err := s.lookupOwnerToken(r.Context(), tokenHash(raw))
	if err != nil || !token.ActiveAt(time.Now()) {
		return ""
	}
	return token.OwnerID
}

func (s *Server) enforceStrictRateLimitWithIdentity(w http.ResponseWriter, r *http.Request, identity string) bool {
	if isI2PBackendRequest(r) {
		identity = "i2p"
	}
	if requestIsAllowlisted(r) {
		return true
	}
	cfg := s.configSnapshot()
	if cfg == nil || s.db == nil {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
		return false
	}
	rule := cfg.Server.RateLimit.Strict
	key := identity
	wait, err := s.cacheCounters.consume(s.db, key, "strict", rule.Requests, time.Duration(rule.Window)*time.Second, time.Now())
	if err != nil {
		writeRequestLimitError(w, r, http.StatusServiceUnavailable, "RATE_LIMIT_UNAVAILABLE", "errors.service_unavailable")
		return false
	}
	if wait > 0 {
		metrics.RateLimitRequests.WithLabelValues("strict", "limited").Inc()
		metrics.RateLimitBlocked.WithLabelValues("strict").Inc()
		warnSecurityAuditFailure("strict rate-limit hit", s.db.RecordRateLimitHit("strict", s.auditClientIP(r)))
		s.writeRateLimitResponse(w, r, wait)
		return false
	}
	metrics.RateLimitRequests.WithLabelValues("strict", "allowed").Inc()
	return true
}

func writeRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	seconds := int(wait.Seconds()) + 1
	respondJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "RATE_LIMITED", "message": i18n.T(i18n.FromContext(r.Context()), "errors.rate_limited", map[string]any{"seconds": seconds}), "details": map[string]any{}})
}

func (s *Server) writeRateLimitResponse(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	if !visitorRateLimitHTMLRequest(r) {
		writeRateLimited(w, r, wait)
		return
	}
	seconds := int(wait.Seconds()) + 1
	message := i18n.T(i18n.FromContext(r.Context()), "errors.rate_limited", map[string]any{"seconds": seconds})
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("Cache-Control", "no-store")
	ctx := context.WithValue(r.Context(), visitorFlashContextKey{}, visitorFlashMessage{Type: "warning", Text: message})
	r = r.WithContext(ctx)
	lang := i18n.FromContext(r.Context())
	statusText := localizedHTTPStatus(lang, http.StatusTooManyRequests, http.StatusText(http.StatusTooManyRequests))
	content, err := renderPageTemplate(r, "template/page/error.tmpl", "content", struct {
		Lang       string
		StatusCode int
		StatusText string
		Message    string
	}{Lang: lang, StatusCode: http.StatusTooManyRequests, StatusText: statusText})
	if err != nil {
		renderFallbackErrorResponse(w, r, http.StatusTooManyRequests)
		return
	}
	s.writePublicPageStatus(w, r, http.StatusTooManyRequests, publicPage{
		Title:       statusText,
		PageHeading: strconv.Itoa(http.StatusTooManyRequests) + " " + statusText,
		Body:        content,
	})
}

func visitorRateLimitHTMLRequest(r *http.Request) bool {
	if r == nil || strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/static/") {
		return false
	}
	if destination := r.Header.Get("Sec-Fetch-Dest"); destination != "" && destination != "document" {
		return false
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return accept == "" || strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*")
}

func rateLimitIdentity(db *database.DB, cfg *config.ServerConfig, r *http.Request) string {
	if isI2PBackendRequest(r) {
		return "i2p"
	}
	if cfg != nil && db != nil {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			raw := parts[1]
			if strings.HasPrefix(raw, "adm_") {
				provided := []byte(tokenHash(raw))
				expected := []byte(tokenHash(cfg.Secrets.Server.Token))
				if operatorTokenUsable(cfg) && subtle.ConstantTimeCompare(provided, expected) == 1 {
					return "token:" + tokenHash(raw)
				}
			}
			if strings.HasPrefix(raw, "own_") {
				if token, err := db.APITokenByHash(tokenHash(raw)); err == nil && token.ActiveAt(time.Now()) {
					return "token:" + tokenHash(raw)
				}
			}
		}
	}
	return "ip:" + requestIP(r.RemoteAddr)
}

func rateLimitClientAddress(r *http.Request) string {
	if isI2PBackendRequest(r) {
		return "i2p"
	}
	return requestIP(r.RemoteAddr)
}

func requestIP(remoteAddress string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(remoteAddress)), "tor:") {
		return strings.TrimSpace(remoteAddress)
	}
	if strings.EqualFold(strings.TrimSpace(remoteAddress), "tor") {
		return "tor"
	}
	if ip, ok := normalizeProxyIP(remoteAddress); ok {
		return ip.String()
	}
	return "unknown"
}

func isHealthPath(path string) bool {
	if path == "/healthz" || path == "/server/healthz" || path == "/api/healthz" {
		return true
	}
	if !strings.HasPrefix(path, "/api/") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/api/"), "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "server" && (parts[2] == "healthz" || parts[2] == "healthz.txt")
}
