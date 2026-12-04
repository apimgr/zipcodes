package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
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

func TestPermanentIPBlocksYieldToAllowlist(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.Security.BlockedIPs = []config.AllowlistEntry{{CIDR: "192.0.2.0/24", Description: "blocked range"}}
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
		cfg.Server.Security.BlockedIPs = []config.AllowlistEntry{{CIDR: "192.0.2.0/24"}}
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
	cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
		RequestFlood: config.RequestFloodConfig{Multiplier: 2, Window: "1m", BlockDuration: "1h"},
		AutoBlockIP:  true,
		AutoAlert:    true,
	}
	alertCount := 0
	middleware := rateLimitMiddlewareWithAlert(db, nil, func(address, details string) {
		alertCount++
		if address != "203.0.113.8" || details == "" {
			t.Errorf("abuse alert = %q, %q", address, details)
		}
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	wants := []int{http.StatusNoContent, http.StatusTooManyRequests, http.StatusForbidden}
	for index, want := range wants {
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

func TestAutomaticIPBlockRespectsAutoAlert(t *testing.T) {
	for _, test := range []struct {
		autoAlert   bool
		wantNotices int
	}{
		{autoAlert: false, wantNotices: 0},
		{autoAlert: true, wantNotices: 1},
	} {
		t.Run(strconv.FormatBool(test.autoAlert), func(t *testing.T) {
			db, err := database.Initialize(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			cfg := config.DefaultConfig()
			cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
			cfg.Server.RateLimit.GlobalBurst = 0
			cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
				RequestFlood: config.RequestFloodConfig{Multiplier: 1, Window: "1m", BlockDuration: "1h"},
				AutoBlockIP:  true,
				AutoAlert:    test.autoAlert,
			}
			notices := 0
			alert := func(address, details string) {
				notices++
				if address != "203.0.113.18" || !strings.HasPrefix(details, "IP blocked: request flood blocked for ") {
					t.Errorf("IP-block notification = %q, %q", address, details)
				}
			}
			for index, want := range []bool{false, true} {
				request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
				request.RemoteAddr = "203.0.113.18:1234"
				if got := blockRequestFlood(db, cfg, request, "read", cfg.Server.RateLimit.Read, time.Now().Add(time.Duration(index)*time.Second), alert); got != want {
					t.Fatalf("request %d flood=%t, want %t", index+1, got, want)
				}
			}
			if notices != test.wantNotices {
				t.Fatalf("IP-block notifications=%d, want %d", notices, test.wantNotices)
			}
			blocked, err := db.IsTemporaryIPBlocked("203.0.113.18", time.Now())
			if err != nil || !blocked {
				t.Fatalf("temporary block active=%t err=%v", blocked, err)
			}
		})
	}
}

func TestRequestFloodIsThrottledAndAlertsWhenAutoBlockIsDisabled(t *testing.T) {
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
	cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
		RequestFlood: config.RequestFloodConfig{Multiplier: 2, Window: "1m", BlockDuration: "1h"},
		AutoBlockIP:  false,
		AutoAlert:    true,
	}
	alertCount := 0
	middleware := rateLimitMiddlewareWithAlert(db, nil, func(address, details string) {
		alertCount++
		if address != "203.0.113.9" || details != "request flood throttled" {
			t.Errorf("abuse alert = %q, %q", address, details)
		}
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index, want := range []int{http.StatusNoContent, http.StatusTooManyRequests, http.StatusTooManyRequests, http.StatusTooManyRequests} {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "203.0.113.9:1234"
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("request %d status=%d want=%d body=%s", index+1, response.Code, want, response.Body.String())
		}
	}
	if alertCount != 1 {
		t.Fatalf("abuse alert count=%d, want 1", alertCount)
	}
	blocked, err := db.IsTemporaryIPBlocked("203.0.113.9", time.Now())
	if err != nil || blocked {
		t.Fatalf("temporary block active=%t err=%v, want no block", blocked, err)
	}
}

func TestTokenAbuseCountsRejectedRequestsAcrossIPsWithoutBlockingThem(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
		cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
			RequestFlood: config.RequestFloodConfig{Multiplier: 1000, Window: "1m", BlockDuration: "1h"},
			AutoBlockIP:  true,
			AutoAlert:    true,
		}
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
	for _, address := range []string{"203.0.113.21", "203.0.113.22"} {
		blocked, err := db.IsTemporaryIPBlocked(address, time.Now())
		if err != nil || blocked {
			t.Fatalf("token abuse blocked shared source IP %s: blocked=%t err=%v", address, blocked, err)
		}
	}
}

func TestTokenAbuseRejectedRequestsStillCountTowardIPFlood(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
		cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
			RequestFlood: config.RequestFloodConfig{Multiplier: 11, Window: "1m", BlockDuration: "1h"},
			AutoBlockIP:  true,
			AutoAlert:    false,
		}
	})
	_, rawToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	middleware := rateLimitMiddlewareWithAlert(db, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index := range 12 {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/zipcodes/90210", nil)
		request.RemoteAddr = "203.0.113.31:1234"
		request.Header.Set("Authorization", "Bearer "+rawToken)
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		want := http.StatusTooManyRequests
		switch index {
		case 0:
			want = http.StatusNoContent
		case 11:
			want = http.StatusForbidden
		}
		if response.Code != want {
			t.Fatalf("request %d status=%d want=%d body=%s", index+1, response.Code, want, response.Body.String())
		}
		blocked, err := db.IsTemporaryIPBlocked("203.0.113.31", time.Now())
		if err != nil {
			t.Fatalf("read temporary IP block: %v", err)
		}
		if index < 11 && blocked {
			t.Fatalf("IP was blocked before the independent flood threshold on request %d", index+1)
		}
		if index == 11 && !blocked {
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
	cfg.Server.Security.AbuseDetection = config.AbuseDetectionConfig{
		RequestFlood: config.RequestFloodConfig{Multiplier: 1, Window: "1m", BlockDuration: "1h"},
		AutoBlockIP:  true,
		AutoAlert:    true,
	}
	alertCount := 0
	alert := func(address, details string) {
		alertCount++
		if address != "tor" || details != "request flood detected and throttled on Tor" {
			t.Errorf("Tor abuse alert = %q, %q", address, details)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "http://example.onion/", nil)
	request.RemoteAddr = "tor:circuit-1"
	if blockRequestFlood(db, cfg, request, "read", cfg.Server.RateLimit.Read, time.Now(), alert) {
		t.Fatal("first Tor request was treated as a flood")
	}
	if !blockRequestFlood(db, cfg, request, "read", cfg.Server.RateLimit.Read, time.Now().Add(time.Millisecond), alert) {
		t.Fatal("Tor flood did not throttle the circuit")
	}
	if alertCount != 1 {
		t.Fatalf("Tor abuse alert count=%d, want 1", alertCount)
	}
}
