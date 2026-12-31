package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestStartupMaintenanceHealthContract(t *testing.T) {
	since := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	last := since.Add(time.Minute)
	next := last.Add(30 * time.Second)
	serverConfig := config.DefaultConfig()
	serverConfig.Server.Healthz.RootAlias = true
	const privateFailure = "driver error: password=secret /srv/private/server.db"
	handler := startupMaintenanceHandler(serverConfig, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", privateFailure, since, 2, 4, 30*time.Second, &last, &next)
	for _, path := range []string{"/healthz", "/api/v1/server/healthz"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", "application/json")
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s returned %d", path, recorder.Code)
		}
		var response map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("%s response is not JSON: %v", path, err)
		}
		if response["status"] != "maintenance" {
			t.Fatalf("%s status = %v", path, response["status"])
		}
		if response["version"] != "1.2.3" || response["go_version"] == "" {
			t.Fatalf("%s build identity = version %v, go_version %v", path, response["version"], response["go_version"])
		}
		checks := response["checks"].(map[string]any)
		stats := response["stats"].(map[string]any)
		features := response["features"].(map[string]any)
		cache := features["cache"].(map[string]any)
		if checks["database"] != "error" || cache["fallback"] != false {
			t.Fatalf("%s maintenance health dependencies = checks %#v features %#v", path, checks, features)
		}
		if stats["active_connections"] != float64(1) {
			t.Fatalf("%s active_connections = %v, want 1 for the health request", path, stats["active_connections"])
		}
		maintenance, ok := response["maintenance"].(map[string]any)
		if !ok || maintenance["reason"] != "database_connection" {
			t.Fatalf("%s maintenance = %#v", path, response["maintenance"])
		}
		if maintenance["message"] != "The service is temporarily unavailable." || strings.Contains(recorder.Body.String(), privateFailure) || strings.Contains(recorder.Body.String(), "password=secret") {
			t.Fatalf("%s exposed startup failure details: %#v", path, maintenance)
		}
		selfHealing := maintenance["self_healing"].(map[string]any)
		if selfHealing["enabled"] != true || selfHealing["attempts"] != float64(2) || selfHealing["last_attempt"] == nil || selfHealing["next_attempt"] == nil {
			t.Fatalf("%s self-healing = %#v", path, selfHealing)
		}
	}
	textRecorder := httptest.NewRecorder()
	textRequest := httptest.NewRequest(http.MethodGet, "/healthz.txt", nil)
	textRequest.Header.Set("Accept", "text/plain")
	handler.ServeHTTP(textRecorder, textRequest)
	if textRecorder.Code != http.StatusServiceUnavailable || !strings.Contains(textRecorder.Body.String(), "The service is temporarily unavailable.") || strings.Contains(textRecorder.Body.String(), privateFailure) || strings.Contains(textRecorder.Body.String(), "password=secret") {
		t.Fatalf("text health exposed startup failure details: status=%d body=%s", textRecorder.Code, textRecorder.Body.String())
	}
}

func TestWaitForDatabaseContinuesWhenOneListenerCannotBind(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.SelfHealing.RetryInterval = "1ms"
	var listenCalls int
	listen := func(network, address string) (net.Listener, error) {
		listenCalls++
		if listenCalls == 1 {
			return nil, errors.New("port is occupied")
		}
		return net.Listen(network, "127.0.0.1:0")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	db, dispatchers, err := waitForDatabaseWithNotifier(ctx, cfg, "127.0.0.1", "8000,8001", nil, listen, errors.New("initial database failure"), func() (*database.DB, error) {
		return database.InitializeWithPool(filepath.Join(t.TempDir(), "server.db"), 2, 1, time.Minute, time.Minute)
	}, func(string, ...any) {}, "1.0.0", "2026-11-28T00:00:00Z", "abcdef0", &tls.Config{}, nil)
	if err != nil {
		t.Fatalf("wait for database after partial listener bind: %v", err)
	}
	if db == nil {
		t.Fatal("database recovery returned no database")
	}
	if err := db.Close(); err != nil {
		t.Errorf("close recovered database: %v", err)
	}
	if len(dispatchers) != 2 || dispatchers[0] != nil || dispatchers[1] == nil {
		t.Fatalf("partial listener dispatchers = %#v, want unavailable first port and available second port", dispatchers)
	}
	for _, dispatcher := range dispatchers {
		if dispatcher != nil {
			if err := dispatcher.Close(); err != nil {
				t.Errorf("close listener dispatcher: %v", err)
			}
		}
	}
}

func TestWaitForDatabaseRequiresAtLeastOneListener(t *testing.T) {
	cfg := config.DefaultConfig()
	listen := func(string, string) (net.Listener, error) {
		return nil, errors.New("port is occupied")
	}
	initialized := false
	_, dispatchers, err := waitForDatabaseWithNotifier(context.Background(), cfg, "127.0.0.1", "8000,8001", nil, listen, errors.New("initial database failure"), func() (*database.DB, error) {
		initialized = true
		return nil, nil
	}, func(string, ...any) {}, "1.0.0", "2026-11-28T00:00:00Z", "abcdef0", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no server listener could be bound") || !strings.Contains(err.Error(), "port is occupied") || !strings.Contains(err.Error(), "check the listener address") {
		t.Fatalf("all-listener bind result = dispatchers %v, err %v", dispatchers, err)
	}
	if initialized {
		t.Fatal("database recovery started without any bound listener")
	}
}

func TestWaitForDatabaseServesMaintenanceThenRecovers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.SelfHealing.RetryInterval = "500ms"
	var listener net.Listener
	var listenerMu sync.Mutex
	listen := func(network, address string) (net.Listener, error) {
		created, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			listenerMu.Lock()
			listener = created
			listenerMu.Unlock()
		}
		return created, err
	}
	var calls int
	var notificationsMu sync.Mutex
	var notificationNames []string
	var notificationValues []map[string]string
	initialize := func() (*database.DB, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("temporary database fault")
		}
		return database.InitializeWithPool(filepath.Join(t.TempDir(), "server.db"), 2, 1, time.Minute, time.Minute)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		db          *database.DB
		dispatchers []*ConnectionDispatcher
		err         error
	}
	completed := make(chan result, 1)
	go func() {
		db, dispatchers, err := waitForDatabaseWithNotifier(ctx, cfg, "127.0.0.1", "0", nil, listen, errors.New("initial open failure"), initialize, func(string, ...any) {}, "1.0.0", "2026-11-28T00:00:00Z", "abcdef0", nil, func(template string, values map[string]string) {
			notificationsMu.Lock()
			notificationNames = append(notificationNames, template)
			copyValues := make(map[string]string, len(values))
			for key, value := range values {
				copyValues[key] = value
			}
			notificationValues = append(notificationValues, copyValues)
			notificationsMu.Unlock()
		})
		completed <- result{db: db, dispatchers: dispatchers, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		listenerMu.Lock()
		addr := ""
		if listener != nil {
			addr = listener.Addr().String()
		}
		listenerMu.Unlock()
		if addr != "" {
			response, err := http.Get("http://" + addr + "/api/v1/server/healthz")
			if err == nil {
				var payload map[string]any
				decodeErr := json.NewDecoder(response.Body).Decode(&payload)
				_ = response.Body.Close()
				if decodeErr == nil && payload["status"] == "maintenance" {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("maintenance health listener did not become available")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case got := <-completed:
		if got.err != nil || got.db == nil {
			t.Fatalf("database recovery result: db=%v err=%v", got.db, got.err)
		}
		defer func() {
			if err := got.db.Close(); err != nil {
				t.Errorf("close recovered database: %v", err)
			}
		}()
		for _, dispatcher := range got.dispatchers {
			_ = dispatcher.Close()
		}
		audit, err := os.ReadFile(filepath.Join(testAuditLogDirectory, "audit.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range []string{"server.maintenance_entered", "server.maintenance_exited"} {
			if !strings.Contains(string(audit), event) {
				t.Errorf("maintenance audit log does not contain %q", event)
			}
		}
		notificationsMu.Lock()
		gotNotifications := append([]string(nil), notificationNames...)
		gotValues := append([]map[string]string(nil), notificationValues...)
		notificationsMu.Unlock()
		if !reflect.DeepEqual(gotNotifications, []string{"maintenance_entered", "maintenance_recovered"}) {
			t.Errorf("maintenance notifications = %#v", gotNotifications)
		}
		if len(gotValues) != 2 || gotValues[0]["reason"] != "database_connection" || gotValues[1]["duration"] == "" {
			t.Errorf("maintenance notification values = %#v", gotValues)
		}
	case <-ctx.Done():
		t.Fatal("database did not recover")
	}
}

func TestStartupMaintenanceEntryNotificationDoesNotDependOnDatabaseErrorSwitch(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.DatabaseError.Enabled = false
	cfg.Server.Maintenance.Notify.OnEnter = true
	cfg.Server.Maintenance.SelfHealing.RetryInterval = "1ms"
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var notified []string
	db, dispatchers, err := waitForDatabaseWithNotifier(
		ctx,
		cfg,
		"127.0.0.1",
		"0",
		nil,
		net.Listen,
		errors.New("initial database failure"),
		func() (*database.DB, error) { return database.Initialize(":memory:") },
		func(string, ...any) {},
		"1.0.0",
		"2026-11-28T00:00:00Z",
		"abcdef0",
		nil,
		func(template string, _ map[string]string) { notified = append(notified, template) },
	)
	if err != nil {
		t.Fatalf("database recovery with notification disabled: %v", err)
	}
	if db == nil {
		t.Fatal("database recovery returned a nil database")
	}
	if err := db.Close(); err != nil {
		t.Errorf("close recovered database: %v", err)
	}
	for _, dispatcher := range dispatchers {
		if dispatcher != nil {
			if err := dispatcher.Close(); err != nil {
				t.Errorf("close maintenance dispatcher: %v", err)
			}
		}
	}
	if !reflect.DeepEqual(notified, []string{"maintenance_entered", "maintenance_recovered"}) {
		t.Fatalf("maintenance entry notification list = %#v", notified)
	}
}

func TestStartupMaintenanceHealthExhausted(t *testing.T) {
	recorder := httptest.NewRecorder()
	serverConfig := config.DefaultConfig()
	handler := startupMaintenanceHandler(serverConfig, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 3, 3, 30*time.Second, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	handler.ServeHTTP(recorder, request)
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	maintenance := response["maintenance"].(map[string]any)
	selfHealing := maintenance["self_healing"].(map[string]any)
	if selfHealing["enabled"] != false || selfHealing["exhausted"] != true || selfHealing["next_attempt"] != nil {
		t.Fatalf("self-healing exhaustion = %#v", selfHealing)
	}
}

func TestWaitForDatabaseAuditsExhaustedRecovery(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.SelfHealing.MaxAttempts = 1
	var notificationName string
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, _, err := waitForDatabaseWithNotifier(ctx, cfg, "127.0.0.1", "", nil, nil, errors.New("unavailable"), func() (*database.DB, error) {
		t.Fatal("exhausted recovery should not retry")
		return nil, nil
	}, func(string, ...any) {}, "1.0.0", "", "", nil, func(template string, _ map[string]string) { notificationName = template })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForDatabase error = %v, want context deadline", err)
	}
	audit, err := os.ReadFile(filepath.Join(testAuditLogDirectory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "server.self_healing_exhausted") {
		t.Fatalf("audit log missing self-healing exhaustion: %s", audit)
	}
	if notificationName != "self_healing_exhausted" {
		t.Fatalf("exhaustion notification = %q", notificationName)
	}
}

func TestStartupMaintenanceHealthContentNegotiation(t *testing.T) {
	handler := startupMaintenanceHandler(config.DefaultConfig(), "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)
	for _, test := range []struct {
		name, accept, agent, contentType, body, path string
	}{
		{name: "curl default", agent: "curl/8.0", contentType: "text/plain; charset=utf-8", body: "status: maintenance"},
		{name: "frontend curl uses human health text", agent: "curl/8.0", contentType: "text/plain; charset=utf-8", body: "Maintenance", path: "/server/healthz"},
		{name: "curl explicit json", accept: "application/json", agent: "curl/8.0", contentType: "application/json; charset=utf-8", body: `"status":"maintenance"`},
		{name: "explicit json wins", accept: "application/json", agent: "Mozilla/5.0", contentType: "application/json; charset=utf-8", body: `"status":"maintenance"`},
		{name: "text suffix", accept: "application/json", agent: "Mozilla/5.0", contentType: "text/plain; charset=utf-8", body: "status: maintenance", path: "/api/v1/server/healthz.txt"},
		{name: "text accept", accept: "text/plain", agent: "Mozilla/5.0", contentType: "text/plain; charset=utf-8", body: "status: maintenance"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := test.path
			if path == "" {
				path = "/api/v1/server/healthz"
			}
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("User-Agent", test.agent)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Content-Type") != test.contentType || !strings.Contains(recorder.Body.String(), test.body) {
				t.Fatalf("content-type=%q body=%q", recorder.Header().Get("Content-Type"), recorder.Body.String())
			}
			if test.contentType == "text/plain; charset=utf-8" {
				if strings.HasPrefix(test.path, "/server/") {
					if !strings.Contains(recorder.Body.String(), "Active connections") || strings.Contains(recorder.Body.String(), "project.name:") {
						t.Fatalf("frontend maintenance text is not the human health layout: %s", recorder.Body.String())
					}
					body := recorder.Body.String()
					for _, value := range []string{"Database connection", "Recovery attempts", "Next retry"} {
						if !strings.Contains(body, value) {
							t.Errorf("frontend maintenance text omitted %q: %s", value, body)
						}
					}
					if strings.Contains(body, "web.health.") || !strings.Contains(body, "Disabled") {
						t.Errorf("frontend maintenance text has untranslated or invalid feature values: %s", body)
					}
					statusIndex := strings.Index(body, "Status")
					maintenanceIndex := strings.Index(body, "Maintenance details")
					versionIndex := strings.Index(body, "Version")
					if statusIndex < 0 || maintenanceIndex < 0 || versionIndex < 0 || statusIndex >= maintenanceIndex || maintenanceIndex >= versionIndex {
						t.Errorf("frontend maintenance fields are out of order: %s", body)
					}
				} else {
					body := recorder.Body.String()
					if !strings.Contains(body, "project.name:") || strings.Contains(body, "Zipcodes API - ") {
						t.Fatalf("machine maintenance text is not the dotted API health layout: %s", body)
					}
					if !strings.Contains(body, "stats.active_connections: 1") {
						t.Fatalf("machine plain health output omitted its active request: %s", body)
					}
					statusIndex := strings.Index(body, "status: maintenance")
					maintenanceIndex := strings.Index(body, "maintenance.reason:")
					versionIndex := strings.Index(body, "version:")
					if statusIndex < 0 || maintenanceIndex < 0 || versionIndex < 0 || statusIndex >= maintenanceIndex || maintenanceIndex >= versionIndex {
						t.Errorf("machine maintenance fields are out of order: %s", body)
					}
					ordered := []string{
						"project.name:", "project.tagline:", "project.description:", "status:", "maintenance.reason:",
						"maintenance.message:", "maintenance.since:", "maintenance.self_healing.enabled:",
						"maintenance.self_healing.exhausted:", "maintenance.self_healing.attempts:",
						"maintenance.self_healing.last_attempt:", "maintenance.self_healing.next_attempt:",
						"version:", "go_version:", "build.commit:", "build.date:", "uptime:", "mode:", "timestamp:",
						"features.tor:", "features.i2p:", "features.geoip:", "features.cache.fallback:", "features.zipcodes:",
						"checks.database:", "checks.cache:", "checks.disk:", "checks.scheduler:", "checks.data_zipcodes:",
						"stats.requests_total:", "stats.requests_24h:", "stats.active_connections:", "stats.zipcodes_total:", "stats.states_total:",
					}
					previous := -1
					for _, key := range ordered {
						index := strings.Index(body, key)
						if index <= previous {
							t.Errorf("machine maintenance field %s is absent or out of order", key)
						}
						previous = index
					}
				}
			}
		})
	}
}

func TestStartupMaintenanceAPIFormatsExposeSafeDatabaseMetadata(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.URL = (&url.URL{Scheme: "postgres", User: url.UserPassword("svc", "private"+"-secret"), Host: "db.example.test", Path: "/zipcodes"}).String()
	handler := startupMaintenanceHandler(cfg, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)

	for _, test := range []struct {
		name, accept, contentType, engine, locality string
	}{
		{name: "json", accept: "application/json", contentType: "application/json; charset=utf-8", engine: `"db_type":"postgres"`, locality: `"db_locality":"remote"`},
		{name: "text", accept: "text/plain", contentType: "text/plain; charset=utf-8", engine: "db_type: postgres", locality: "db_locality: remote"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("User-Agent", "Mozilla/5.0")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			body := recorder.Body.String()
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Content-Type") != test.contentType {
				t.Fatalf("status=%d content-type=%q body=%s", recorder.Code, recorder.Header().Get("Content-Type"), body)
			}
			if !strings.Contains(body, test.engine) || !strings.Contains(body, test.locality) {
				t.Fatalf("database metadata missing from startup health: %s", body)
			}
			if strings.Contains(body, "private-secret") || strings.Contains(body, "db.example.test") || strings.Contains(body, "postgres://") {
				t.Fatalf("database connection details leaked in startup health: %s", body)
			}
			if test.name == "text" {
				modeIndex := strings.Index(body, "mode: ")
				engineIndex := strings.Index(body, test.engine)
				localityIndex := strings.Index(body, test.locality)
				timestampIndex := strings.Index(body, "timestamp: ")
				if modeIndex < 0 || engineIndex <= modeIndex || localityIndex <= engineIndex || timestampIndex <= localityIndex {
					t.Fatalf("startup health text database fields are out of canonical order: %s", body)
				}
			}
		})
	}
}

func TestStartupMaintenanceHealthLocalizesBrandingByRequestLanguage(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Branding.Tagline = map[string]any{"en": "English tagline", "fr": "Accroche francaise"}
	cfg.Server.Branding.Description = map[string]any{"en": "English description", "fr": "Description francaise"}
	handler := startupMaintenanceHandler(cfg, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)

	for _, test := range []struct {
		name, path, accept, tagline, description string
	}{
		{name: "json", path: "/api/v1/server/healthz", accept: "application/json", tagline: `"tagline":"Accroche francaise"`, description: `"description":"Description francaise"`},
		{name: "dotted text", path: "/api/v1/server/healthz.txt", accept: "text/plain", tagline: "project.tagline: Accroche francaise", description: "project.description: Description francaise"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("Accept-Language", "fr")
			request.Header.Set("User-Agent", "Mozilla/5.0")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), test.tagline) || !strings.Contains(recorder.Body.String(), test.description) {
				t.Fatalf("startup maintenance branding did not resolve French: %d %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestStartupMaintenanceFrontendHealthPageAndRootAlias(t *testing.T) {
	serverConfig := config.DefaultConfig()
	handler := startupMaintenanceHandler(serverConfig, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 2, 4, 30*time.Second, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("frontend health response = %d %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	body := recorder.Body.String()
	if strings.Count(body, "<h1") != 1 || !strings.Contains(body, `lang="en"`) || !strings.Contains(body, `class="site-header"`) || !strings.Contains(body, `class="site-footer"`) || !strings.Contains(body, "temporarily unavailable") || !strings.Contains(body, "Recovery attempts") || !strings.Contains(body, "Active connections</dt><dd>1</dd>") || recorder.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("maintenance page contract failed: h1=%d lang=%t header=%t footer=%t message=%t attempts=%t active_connections=%t robots=%q", strings.Count(body, "<h1"), strings.Contains(body, `lang="en"`), strings.Contains(body, `class="site-header"`), strings.Contains(body, `class="site-footer"`), strings.Contains(body, "database unavailable"), strings.Contains(body, "Recovery attempts"), strings.Contains(body, "Active connections</dt><dd>1</dd>"), recorder.Header().Get("X-Robots-Tag"))
	}

	request = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	request.Header.Set("Accept", "application/json")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `"error":"MAINTENANCE"`) {
		t.Fatalf("disabled root health alias unexpectedly served health data: %s", recorder.Body.String())
	}

	serverConfig.Server.Healthz.RootAlias = true
	handler = startupMaintenanceHandler(serverConfig, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 2, 4, 30*time.Second, nil, nil)
	request = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `class="site-header"`) || strings.Count(recorder.Body.String(), "<h1") != 1 {
		t.Fatalf("enabled root health alias page = %s", recorder.Body.String())
	}
}

func TestStartupMaintenanceHealthPageLocalizesAllSupportedLanguages(t *testing.T) {
	serverConfig := config.DefaultConfig()
	handler := startupMaintenanceHandler(serverConfig, "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 2, 4, 30*time.Second, nil, nil)
	cases := []struct {
		language  string
		label     string
		direction string
	}{
		{language: "en", label: "Maintenance details", direction: `dir="ltr"`},
		{language: "de", label: "Wartungsdetails", direction: `dir="ltr"`},
		{language: "es", label: "Detalles del mantenimiento", direction: `dir="ltr"`},
		{language: "fr", label: "Détails de maintenance", direction: `dir="ltr"`},
		{language: "it", label: "Dettagli della manutenzione", direction: `dir="ltr"`},
		{language: "ar", label: "تفاصيل الصيانة", direction: `dir="rtl"`},
	}
	for _, tc := range cases {
		t.Run(tc.language, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/healthz?lang="+tc.language, nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", "Mozilla/5.0")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if !strings.Contains(recorder.Body.String(), tc.label) || !strings.Contains(recorder.Body.String(), tc.direction) {
				t.Fatalf("maintenance page did not localize %s: %s", tc.language, recorder.Body.String())
			}
		})
	}
}

func TestStartupMaintenanceUnavailableRouteUsesCanonicalDetailsAndHeaders(t *testing.T) {
	handler := startupMaintenanceHandler(config.DefaultConfig(), "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 3, 3, 45*time.Second, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/90210", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
	if recorder.Header().Get("Retry-After") != "45" || recorder.Header().Get("X-Maintenance-Mode") != "true" || recorder.Header().Get("X-Maintenance-Reason") != "database_connection" {
		t.Fatalf("maintenance headers = %#v", recorder.Header())
	}
	requestID := recorder.Header().Get("X-Request-ID")
	if len(requestID) != 36 || recorder.Header().Get("X-Content-Type-Options") != "nosniff" || recorder.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("maintenance security headers = %#v", recorder.Header())
	}
	var response struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Details struct {
			Reason      string `json:"reason"`
			SelfHealing bool   `json:"self_healing"`
			RequestID   string `json:"request_id"`
		} `json:"details"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.OK || response.Error != "MAINTENANCE" || response.Details.Reason != "database_connection" || response.Details.SelfHealing || response.Details.RequestID != requestID {
		t.Fatalf("maintenance error response = %#v", response)
	}
}

func TestStartupMaintenanceUnavailableRouteNegotiatesResponse(t *testing.T) {
	handler := startupMaintenanceHandler(config.DefaultConfig(), "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)
	for _, test := range []struct {
		name, path, accept, agent, language, contentType, contains string
	}{
		{name: "api curl defaults to text", path: "/api/v1/zipcodes/90210", agent: "curl/8.0", contentType: "text/plain; charset=utf-8", contains: "ERROR: MAINTENANCE:"},
		{name: "explicit json beats curl", path: "/api/v1/zipcodes/90210", accept: "application/json", agent: "curl/8.0", contentType: "application/json; charset=utf-8", contains: `"error":"MAINTENANCE"`},
		{name: "API error uses accepted language", path: "/api/v1/zipcodes/90210", accept: "application/json", agent: "Mozilla/5.0", language: "es", contentType: "application/json; charset=utf-8", contains: `"message":"El servicio no está disponible temporalmente."`},
		{name: "browser gets html", path: "/contact", accept: "text/html", agent: "Mozilla/5.0", contentType: "text/html; charset=utf-8", contains: ">Service unavailable</h1>"},
		{name: "frontend curl gets text", path: "/contact", agent: "curl/8.0", contentType: "text/plain; charset=utf-8", contains: "ERROR: MAINTENANCE:"},
		{name: "frontend json gets api envelope", path: "/contact", accept: "application/json", agent: "Mozilla/5.0", contentType: "application/json; charset=utf-8", contains: `"error":"MAINTENANCE"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("User-Agent", test.agent)
			request.Header.Set("Accept-Language", test.language)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Content-Type") != test.contentType || !strings.Contains(recorder.Body.String(), test.contains) {
				t.Fatalf("status=%d content-type=%q body=%q", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
			}
		})
	}
}

func TestStartupMaintenanceErrorPageUsesSharedShell(t *testing.T) {
	handler := startupMaintenanceHandler(config.DefaultConfig(), "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/contact", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	for _, marker := range []string{`class="skip-link"`, `class="site-header"`, `class="site-footer"`, `class="page-title"`} {
		if !strings.Contains(body, marker) {
			t.Errorf("maintenance error page is missing %s", marker)
		}
	}
	if strings.Count(body, "<main") != 1 || strings.Count(body, "<h1") != 1 {
		t.Fatalf("maintenance error page has invalid landmarks: main=%d h1=%d", strings.Count(body, "<main"), strings.Count(body, "<h1"))
	}
}

func TestStartupMaintenanceHTMLUsesRequestLocale(t *testing.T) {
	handler := startupMaintenanceHandler(config.DefaultConfig(), "v1", "1.2.3", "2026-11-28T00:00:00Z", "abcdef0", "database unavailable", time.Now(), 1, 0, 30*time.Second, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/contact", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Accept-Language", "es")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `lang="es" dir="ltr"`) || !strings.Contains(recorder.Body.String(), "El servicio no está disponible temporalmente") {
		t.Fatalf("Spanish maintenance page = %s", recorder.Body.String())
	}
}

func TestRetryAfterSecondsRoundsUp(t *testing.T) {
	for _, test := range []struct {
		interval time.Duration
		want     int
	}{{0, 1}, {1500 * time.Millisecond, 2}, {45 * time.Second, 45}} {
		if got := retryAfterSeconds(test.interval); got != test.want {
			t.Errorf("retryAfterSeconds(%s) = %d, want %d", test.interval, got, test.want)
		}
	}
}
