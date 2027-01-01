package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
)

func TestAbuseThresholdSaturatesWithoutOverflow(t *testing.T) {
	maximum := int(^uint(0) >> 1)
	tests := []struct {
		requests   int
		multiplier int
		want       int
	}{
		{requests: 11, multiplier: 10, want: 110},
		{requests: maximum/10 + 1, multiplier: 10, want: maximum},
		{requests: maximum, multiplier: maximum, want: maximum},
		{requests: 0, multiplier: 10, want: 0},
		{requests: 10, multiplier: 0, want: 0},
	}
	for _, test := range tests {
		if got := abuseThreshold(test.requests, test.multiplier); got != test.want {
			t.Errorf("abuseThreshold(%d, %d) = %d, want %d", test.requests, test.multiplier, got, test.want)
		}
	}
}

func TestApplyConfigNotifiesOnlyNewPermanentIPBlocks(t *testing.T) {
	previous := config.DefaultConfig()
	previous.Server.Security.IPBlock.Addresses = []config.AllowlistEntry{{CIDR: "192.0.2.1/32", Description: "existing"}}
	server := &Server{config: previous}
	var notices []config.AllowlistEntry
	server.SetIPBlockAlertHandler(func(address, reason string) {
		notices = append(notices, config.AllowlistEntry{CIDR: address, Description: reason})
	})
	next := config.DefaultConfig()
	next.Server.Security.IPBlock.Addresses = []config.AllowlistEntry{
		{CIDR: "192.0.2.1/32", Description: "existing"},
		{CIDR: "198.51.100.8/32", Description: "operator block"},
	}
	server.ApplyConfig(next)
	want := []config.AllowlistEntry{{CIDR: "198.51.100.8/32", Description: "operator block"}}
	if !reflect.DeepEqual(notices, want) {
		t.Fatalf("configured IP-block notifications = %#v, want %#v", notices, want)
	}
}

func TestPermanentIPBlocksYieldToAllowlist(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.Security.IPBlock.Addresses = []config.AllowlistEntry{{CIDR: "192.0.2.0/24", Description: "blocked range"}}
	cfg.Server.Security.Allowlist = []config.AllowlistEntry{{CIDR: "192.0.2.44/32"}}
	srv := &Server{db: db, config: cfg}
	middleware := srv.ipBlockMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		address string
		want    int
	}{{"192.0.2.44:1000", http.StatusNoContent}, {"192.0.2.45:1000", http.StatusForbidden}} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/90210", nil)
		request.RemoteAddr = test.address
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		if response.Code != test.want {
			t.Errorf("request from %s status=%d, want %d", test.address, response.Code, test.want)
		}
	}
}

func TestPermanentIPBlockPageUsesRequestLanguage(t *testing.T) {
	srv, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Security.IPBlock.Addresses = []config.AllowlistEntry{{CIDR: "192.0.2.0/24"}}
	})
	handler := i18n.LanguageContextMiddleware(srv.ipBlockMiddleware(http.NotFoundHandler()))
	request := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	request.RemoteAddr = "192.0.2.45:1000"
	request.Header.Set("User-Agent", "Mozilla/5.0")
	request.Header.Set("Accept-Language", "fr")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("blocked page status=%d want=%d body=%s", response.Code, http.StatusForbidden, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "Requête bloquée") || !strings.Contains(response.Body.String(), "La requête a été bloquée par la politique de sécurité.") {
		t.Fatalf("blocked page did not use French copy: %s", response.Body.String())
	}
}

func TestRateLimitFloodCountsRejectedRequestsAndCreatesTemporaryBlock(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg, err := config.LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
	cfg.Server.RateLimit.GlobalBurst = 0
	alertCount := 0
	middleware := rateLimitMiddlewareWithAlert(db, nil, func(address, details string) {
		alertCount++
		if address != "203.0.113.8" || details == "" {
			t.Errorf("abuse alert = %q, %q", address, details)
		}
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index := range 11 {
		want := http.StatusTooManyRequests
		switch index {
		case 0:
			want = http.StatusNoContent
		case 10:
			want = http.StatusForbidden
		}
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "203.0.113.8:1234"
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("request %d status=%d want=%d body=%s", index+1, response.Code, want, response.Body.String())
		}
	}
	if alertCount != 1 {
		t.Fatalf("abuse alert count=%d, want 1", alertCount)
	}
	blocked, err := db.IsTemporaryIPBlocked("203.0.113.8", time.Now())
	if err != nil || !blocked {
		t.Fatalf("temporary block active=%t err=%v", blocked, err)
	}
}

func TestRequestFloodAlwaysBlocksAndAlerts(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
	cfg.Server.RateLimit.GlobalBurst = 0
	notices := 0
	alert := func(address, details string) {
		notices++
		if address != "203.0.113.18" || details != "IP blocked: request flood blocked for 1h0m0s" {
			t.Errorf("IP-block notification = %q, %q", address, details)
		}
	}
	started := time.Now()
	for index := range 11 {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "203.0.113.18:1234"
		got := blockRequestFlood(db, cfg, request, "read", cfg.Server.RateLimit.Read, started.Add(time.Duration(index)*time.Second), alert)
		if got != (index == 10) {
			t.Fatalf("request %d flood=%t, want %t", index+1, got, index == 10)
		}
	}
	if notices != 1 {
		t.Fatalf("IP-block notifications=%d, want 1", notices)
	}
	blocked, err := db.IsTemporaryIPBlocked("203.0.113.18", started.Add(10*time.Second))
	if err != nil || !blocked {
		t.Fatalf("temporary block active=%t err=%v", blocked, err)
	}
	blocked, err = db.IsTemporaryIPBlocked("203.0.113.18", started.Add(61*time.Minute))
	if err != nil || blocked {
		t.Fatalf("temporary block after fixed one-hour expiry=%t err=%v", blocked, err)
	}
}

func TestI2PRequestFloodUsesSharedBucketWithoutBlockingLoopback(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
	var flooded bool
	var notices int
	handler := I2PBackendHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		flooded = blockRequestFlood(db, cfg, r, "read", cfg.Server.RateLimit.Read, time.Now(), func(address, details string) {
			notices++
			if address != "i2p" || details != "request flood detected and throttled on I2P" {
				t.Errorf("I2P flood notification = %q, %q", address, details)
			}
		})
	}))
	request := httptest.NewRequest(http.MethodGet, "http://visitor.b32.i2p/", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	for index := range 11 {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.Clone(request.Context()))
		if got := flooded; got != (index == 10) {
			t.Fatalf("request %d flood=%t, want %t", index+1, got, index == 10)
		}
	}
	blocked, err := db.IsTemporaryIPBlocked("127.0.0.1", time.Now())
	if err != nil || blocked {
		t.Fatalf("I2P flood created loopback IP block: blocked=%t err=%v", blocked, err)
	}
	if notices != 1 {
		t.Fatalf("I2P flood notifications=%d, want 1", notices)
	}
}

func TestNormalizedClassLimitUsesFixedSixtySecondWindow(t *testing.T) {
	for _, test := range []struct {
		requests int
		window   int
		want     int
	}{
		{requests: 60, window: 60, want: 60},
		{requests: 10, window: 300, want: 2},
		{requests: 10, window: 90, want: 7},
		{requests: 1, window: 120, want: 1},
		{requests: 0, window: 60, want: 0},
	} {
		limit := config.RateLimitRule{Requests: test.requests, Window: test.window}
		if got := normalizedClassRequests(limit, time.Minute); got != test.want {
			t.Errorf("normalizedClassRequests(%+v) = %d, want %d", limit, got, test.want)
		}
	}
}

func TestTokenAbuseCountsRejectedRequestsAcrossIPsWithoutBlockingThem(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close logging manager: %v", err)
		}
	})
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
	})
	_, rawToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	alertCount := 0
	middleware := rateLimitMiddlewareWithAlert(db, nil, func(address, details string) {
		alertCount++
		if address != "203.0.113.21" || strings.Contains(details, rawToken) || !strings.HasPrefix(details, "token-scoped API abuse; reference token:") {
			t.Errorf("token-abuse alert leaked or misidentified its subject: %q, %q", address, details)
		}
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index := range 11 {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/zipcodes/90210", nil)
		request.RemoteAddr = []string{"203.0.113.21:1234", "203.0.113.22:1234"}[index%2]
		request.Header.Set("Authorization", "Bearer "+rawToken)
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		if index == 9 && alertCount != 0 {
			t.Fatalf("token abuse triggered before requests exceeded the 10x threshold")
		}
		if index == 10 && alertCount != 1 {
			t.Fatalf("token abuse alert count after the 11th request = %d, want 1", alertCount)
		}
		if index > 0 && response.Code != http.StatusTooManyRequests {
			t.Fatalf("request %d status=%d, want rate limit response", index+1, response.Code)
		}
	}
	otherClass := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/server/preferences", nil)
	otherClass.RemoteAddr = "203.0.113.23:1234"
	otherClass.Header.Set("Authorization", "Bearer "+rawToken)
	otherClassResponse := httptest.NewRecorder()
	middleware.ServeHTTP(otherClassResponse, otherClass)
	if otherClassResponse.Code != http.StatusTooManyRequests || alertCount != 1 {
		t.Fatalf("cross-class abuse response = %d, alerts=%d; want 429 and one token-wide alert", otherClassResponse.Code, alertCount)
	}
	restartedMiddleware := rateLimitMiddlewareWithAlert(db, nil, func(string, string) {
		alertCount++
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	restartedRequest := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/zipcodes/90210", nil)
	restartedRequest.RemoteAddr = "203.0.113.21:1234"
	restartedRequest.Header.Set("Authorization", "Bearer "+rawToken)
	restartedResponse := httptest.NewRecorder()
	restartedMiddleware.ServeHTTP(restartedResponse, restartedRequest)
	if restartedResponse.Code != http.StatusTooManyRequests || alertCount != 1 {
		t.Fatalf("fresh middleware abuse response = %d, alerts=%d; want 429 and the shared one-hour alert cooldown", restartedResponse.Code, alertCount)
	}
	for _, address := range []string{"203.0.113.21", "203.0.113.22"} {
		blocked, err := db.IsTemporaryIPBlocked(address, time.Now())
		if err != nil || blocked {
			t.Fatalf("token abuse blocked shared source IP %s: blocked=%t err=%v", address, blocked, err)
		}
	}
	auditLog, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(auditLog), `"event":"abuse.api_abuse"`); got != 1 {
		t.Fatalf("API abuse audit event count = %d, want one abuse.api_abuse event; audit log: %s", got, auditLog)
	}
}

func TestTokenAbuseThrottleIsFifteenMinutesAndTokenScoped(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
	})
	_, firstRaw, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	_, secondRaw, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	firstIdentity := "token:" + tokenHash(firstRaw)
	secondIdentity := "token:" + tokenHash(secondRaw)
	limit := config.RateLimitRule{Requests: 1, Window: 60}
	started := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	for index := range 10 {
		if wait, detected, err := consumeTokenAbuse(db, firstIdentity, "read", limit, started.Add(time.Duration(index)*time.Second)); err != nil || detected || wait != 0 {
			t.Fatalf("request %d abuse state = (%s, %t, %v), want (0, false, nil)", index+1, wait, detected, err)
		}
	}
	throttleStart := started.Add(10 * time.Second)
	if wait, detected, err := consumeTokenAbuse(db, firstIdentity, "read", limit, throttleStart); err != nil || !detected || wait != tokenAbuseThrottleDuration {
		t.Fatalf("threshold abuse state = (%s, %t, %v), want (15m, true, nil)", wait, detected, err)
	}
	if wait, detected, err := consumeTokenAbuse(db, firstIdentity, "read", limit, throttleStart.Add(time.Second)); err != nil || !detected || wait <= 0 {
		t.Fatalf("active throttle state = (%s, %t, %v), want a positive retry", wait, detected, err)
	}
	if wait, detected, err := consumeTokenAbuse(db, secondIdentity, "read", limit, throttleStart.Add(time.Second)); err != nil || detected || wait != 0 {
		t.Fatalf("other token state = (%s, %t, %v), want (0, false, nil)", wait, detected, err)
	}
	if wait, detected, err := consumeTokenAbuse(db, firstIdentity, "read", limit, throttleStart.Add(16*time.Minute)); err != nil || detected || wait != 0 {
		t.Fatalf("expired throttle state = (%s, %t, %v), want (0, false, nil)", wait, detected, err)
	}
}

func TestTokenAbuseAlertIntervalIsPersistentAndShared(t *testing.T) {
	_, db := newTestServer(t)
	now := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	identity := "token:abcdef0123456789"
	if allowed, err := reserveTokenAbuseReport(db, identity, now); err != nil || !allowed {
		t.Fatalf("first abuse report reservation = (%t, %v), want (true, nil)", allowed, err)
	}
	if allowed, err := reserveTokenAbuseReport(db, identity, now.Add(59*time.Minute)); err != nil || allowed {
		t.Fatalf("second middleware abuse report reservation = (%t, %v), want (false, nil)", allowed, err)
	}
	if allowed, err := reserveTokenAbuseReport(db, identity, now.Add(time.Hour)); err != nil || !allowed {
		t.Fatalf("expired abuse report reservation = (%t, %v), want (true, nil)", allowed, err)
	}
	if allowed, err := reserveTokenAbuseReport(db, "ip:192.0.2.20", now); err == nil || allowed {
		t.Fatalf("non-token abuse report reservation = (%t, %v), want error", allowed, err)
	}
	if allowed, err := reserveTokenAbuseReport(db, "token:abcdef0123456789", now.Add(61*time.Minute)); err != nil || allowed {
		t.Fatalf("database bucket must not admit a stale earlier timestamp: (%t, %v)", allowed, err)
	}
}

func TestTokenAbuseRejectedRequestsStillCountTowardIPFlood(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
	})
	_, rawToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	middleware := rateLimitMiddlewareWithAlert(db, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index := range 11 {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/zipcodes/90210", nil)
		request.RemoteAddr = "203.0.113.31:1234"
		request.Header.Set("Authorization", "Bearer "+rawToken)
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		want := http.StatusTooManyRequests
		switch index {
		case 0:
			want = http.StatusNoContent
		case 10:
			want = http.StatusForbidden
		}
		if response.Code != want {
			t.Fatalf("request %d status=%d want=%d body=%s", index+1, response.Code, want, response.Body.String())
		}
		blocked, err := db.IsTemporaryIPBlocked("203.0.113.31", time.Now())
		if err != nil {
			t.Fatalf("read temporary IP block: %v", err)
		}
		if index < 10 && blocked {
			t.Fatalf("IP was blocked before the independent flood threshold on request %d", index+1)
		}
		if index == 10 && !blocked {
			t.Fatal("token-throttled request did not count toward the independent IP flood threshold")
		}
	}
}

func TestTorRequestFloodIsThrottledWithoutClearnetIPBlock(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
	alertCount := 0
	alert := func(address, details string) {
		alertCount++
		if address != "tor" || details != "request flood detected and throttled on Tor" {
			t.Errorf("Tor abuse alert = %q, %q", address, details)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "http://example.onion/", nil)
	request.RemoteAddr = "tor:circuit-1"
	for index := range 11 {
		got := blockRequestFlood(db, cfg, request, "read", cfg.Server.RateLimit.Read, time.Now().Add(time.Duration(index)*time.Millisecond), alert)
		if got != (index == 10) {
			t.Fatalf("Tor request %d flood=%t, want %t", index+1, got, index == 10)
		}
	}
	if alertCount != 1 {
		t.Fatalf("Tor abuse alert count=%d, want 1", alertCount)
	}
}
