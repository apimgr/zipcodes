package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/mode"
	"github.com/apimgr/zipcodes/src/server"
)

type startupMaintenancePayload struct {
	Project struct {
		Name        string `json:"name"`
		Tagline     string `json:"tagline"`
		Description string `json:"description"`
	} `json:"project"`
	Status         string                  `json:"status"`
	PendingRestart bool                    `json:"pending_restart,omitempty"`
	RestartReason  []string                `json:"restart_reason,omitempty"`
	Maintenance    *startupMaintenanceInfo `json:"maintenance"`
	Version        string                  `json:"version"`
	GoVersion      string                  `json:"go_version"`
	Build          struct {
		Commit string `json:"commit"`
		Date   string `json:"date"`
	} `json:"build"`
	Uptime     string                `json:"uptime"`
	Mode       string                `json:"mode"`
	DBType     string                `json:"db_type"`
	DBLocality string                `json:"db_locality"`
	Timestamp  time.Time             `json:"timestamp"`
	Features   startupHealthFeatures `json:"features"`
	Checks     startupHealthChecks   `json:"checks"`
	Stats      startupHealthStats    `json:"stats"`
}

type startupOverlayTor struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
}

type startupOverlayI2P struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
	Provider string `json:"provider"`
}

type startupHealthFeatures struct {
	Tor   startupOverlayTor `json:"tor"`
	I2P   startupOverlayI2P `json:"i2p"`
	GeoIP string            `json:"geoip"`
	Cache struct {
		Fallback bool `json:"fallback"`
	} `json:"cache"`
	Zipcodes bool `json:"zipcodes"`
}

type startupHealthChecks struct {
	Database  string `json:"database"`
	Cache     string `json:"cache"`
	Disk      string `json:"disk"`
	Scheduler string `json:"scheduler"`
	Tor       string `json:"tor,omitempty"`
	I2P       string `json:"i2p,omitempty"`
	Zipcodes  string `json:"data_zipcodes"`
}

type startupHealthStats struct {
	RequestsTotal int64 `json:"requests_total"`
	Requests24h   int64 `json:"requests_24h"`
	ActiveConns   int   `json:"active_connections"`
	ZipcodesTotal int64 `json:"zipcodes_total"`
	StatesTotal   int64 `json:"states_total"`
}

type startupMaintenanceInfo struct {
	Reason      string `json:"reason"`
	Message     string `json:"message"`
	Since       string `json:"since"`
	SelfHealing struct {
		Enabled     bool       `json:"enabled"`
		Exhausted   bool       `json:"exhausted"`
		Attempts    int        `json:"attempts"`
		LastAttempt *time.Time `json:"last_attempt"`
		NextAttempt *time.Time `json:"next_attempt"`
	} `json:"self_healing"`
}

func startupMaintenanceHandler(cfg *config.ServerConfig, apiVersion, version, buildDate, commit string, reason string, since time.Time, attempts int, maxAttempts int, retryInterval time.Duration, lastAttempt, nextAttempt *time.Time) http.Handler {
	if strings.TrimSpace(apiVersion) == "" {
		apiVersion = "v1"
	}
	return i18n.LanguageContextMiddlewareWithConfig(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := server.ApplySecurityHeaders(w, r, cfg, apiVersion)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", fmt.Sprint(retryAfterSeconds(retryInterval)))
		w.Header().Set("X-Maintenance-Mode", "true")
		w.Header().Set("X-Maintenance-Reason", "database_connection")
		path := strings.TrimSuffix(r.URL.Path, ".txt")
		frontendHealth := path == "/server/healthz" || path == "/healthz" && cfg.Server.Healthz.Root.Enabled
		apiHealth := path == "/api/"+apiVersion+"/server/healthz" || path == "/api/healthz"
		isHealthPath := frontendHealth || apiHealth
		if !isHealthPath {
			writeStartupMaintenanceError(w, r, cfg, attempts, maxAttempts, requestID)
			return
		}
		accept := strings.ToLower(r.Header.Get("Accept"))
		userAgent := strings.ToLower(r.UserAgent())
		explicitJSON := strings.Contains(accept, "application/json")
		textOutput := strings.HasSuffix(r.URL.Path, ".txt") || strings.Contains(accept, "text/plain") || (!explicitJSON && (strings.Contains(userAgent, "curl/") || strings.Contains(userAgent, "wget/") || strings.Contains(userAgent, "httpie/") || userAgent == ""))
		if textOutput {
			maintenancePage := server.StartupMaintenancePage{
				Version: version, BuildDate: buildDate, Commit: commit, Reason: "database_connection",
				Message: i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), Since: since, Attempts: attempts, MaxAttempts: maxAttempts,
				LastAttempt: lastAttempt, NextAttempt: nextAttempt,
			}
			if frontendHealth {
				server.WriteStartupMaintenanceHealthText(w, r, cfg, maintenancePage)
			} else {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				message := i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil)
				writeStartupMaintenanceText(w, cfg, i18n.FromContext(r.Context()), message, version, buildDate, commit, since, attempts, maxAttempts, lastAttempt, nextAttempt)
			}
			return
		}
		if frontendHealth && !explicitJSON {
			maintenancePage := server.StartupMaintenancePage{
				Version: version, BuildDate: buildDate, Commit: commit, Reason: "database_connection",
				Message: i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), Since: since, Attempts: attempts, MaxAttempts: maxAttempts,
				LastAttempt: lastAttempt, NextAttempt: nextAttempt,
			}
			server.WriteStartupMaintenanceHealthPage(w, r, cfg, maintenancePage)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		var payload startupMaintenancePayload
		branding := cfg.Server.Branding
		if branding.Title == "" {
			branding = config.DefaultConfig().Server.Branding
		}
		payload.Project.Name = branding.Title
		language := i18n.FromContext(r.Context())
		payload.Project.Tagline = config.ResolveBrandingText(branding.Tagline, language, cfg.Server.I18N.DefaultLanguage)
		payload.Project.Description = config.ResolveBrandingText(branding.Description, language, cfg.Server.I18N.DefaultLanguage)
		payload.Status = "maintenance"
		payload.Version = version
		if payload.Version == "" {
			payload.Version = "devel"
		}
		payload.GoVersion = runtime.Version()
		payload.Build.Commit = commit
		payload.Build.Date = buildDate
		payload.Uptime = compactStartupDuration(time.Since(since))
		payload.Mode = mode.GetAppModeString()
		payload.DBType, payload.DBLocality = server.DatabaseHealthMetadata(cfg.Server.Database.Driver, cfg.Server.Database.URL)
		payload.Timestamp = time.Now().UTC().Truncate(time.Second)
		payload.Features.Tor = startupOverlayTor{State: "disabled", Status: "disabled"}
		payload.Features.I2P = startupOverlayI2P{State: "disabled", Status: "disabled", Provider: "none"}
		payload.Features.GeoIP = "active"
		payload.Features.Zipcodes = true
		payload.Checks = startupHealthChecks{Database: "error", Cache: "ok", Disk: "ok", Scheduler: "ok", Zipcodes: "ok"}
		payload.Stats.ActiveConns = 1
		payload.Maintenance = &startupMaintenanceInfo{Reason: "database_connection", Message: i18n.T(language, "errors.service_unavailable", nil), Since: since.UTC().Format(time.RFC3339)}
		payload.Maintenance.SelfHealing.Enabled = maxAttempts == 0 || attempts < maxAttempts
		payload.Maintenance.SelfHealing.Exhausted = maxAttempts > 0 && attempts >= maxAttempts
		payload.Maintenance.SelfHealing.Attempts = attempts
		payload.Maintenance.SelfHealing.LastAttempt = lastAttempt
		if !payload.Maintenance.SelfHealing.Exhausted {
			payload.Maintenance.SelfHealing.NextAttempt = nextAttempt
		}
		_ = json.NewEncoder(w).Encode(payload)
	}), cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.AvailableLanguages)
}

func writeStartupMaintenanceError(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, attempts, maxAttempts int, requestID string) {
	accept := strings.ToLower(r.Header.Get("Accept"))
	userAgent := strings.ToLower(r.UserAgent())
	apiRoute := strings.HasPrefix(r.URL.Path, "/api/")
	textResponse := strings.HasSuffix(r.URL.Path, ".txt")
	jsonResponse := false
	if apiRoute {
		if !textResponse {
			switch {
			case strings.Contains(accept, "application/json"):
				jsonResponse = true
			case strings.Contains(accept, "text/plain"):
				textResponse = true
			case isStartupNonInteractive(userAgent):
				textResponse = true
			default:
				jsonResponse = true
			}
		}
	} else {
		switch {
		case strings.Contains(accept, "application/json"):
			jsonResponse = true
		case strings.Contains(accept, "text/html"):
		case strings.Contains(accept, "text/plain"), isStartupNonInteractive(userAgent):
			textResponse = true
		default:
			jsonResponse = false
		}
	}
	switch {
	case textResponse:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, "ERROR: MAINTENANCE: %s\n", startupRequestLanguageMessage(r))
	case jsonResponse:
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "MAINTENANCE", "message": startupRequestLanguageMessage(r), "details": map[string]any{"reason": "database_connection", "self_healing": maxAttempts == 0 || attempts < maxAttempts, "request_id": requestID}})
	default:
		server.WriteStartupMaintenanceErrorPage(w, r, cfg)
	}
}

func startupRequestLanguageMessage(r *http.Request) string {
	language := i18n.FromAcceptLanguage(r.URL.Query().Get("lang"))
	if language == "" {
		language = i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	}
	return i18n.T(language, "errors.service_unavailable", nil)
}

func isStartupNonInteractive(userAgent string) bool {
	return userAgent == "" || strings.Contains(userAgent, "curl/") || strings.Contains(userAgent, "wget/") || strings.Contains(userAgent, "httpie/")
}

func retryAfterSeconds(interval time.Duration) int {
	return max(1, int(math.Ceil(interval.Seconds())))
}

func writeStartupMaintenanceText(w http.ResponseWriter, cfg *config.ServerConfig, language, message, version, buildDate, commit string, since time.Time, attempts, maxAttempts int, lastAttempt, nextAttempt *time.Time) {
	branding := cfg.Server.Branding
	if branding.Title == "" {
		branding = config.DefaultConfig().Server.Branding
	}
	if version == "" {
		version = "devel"
	}
	if commit == "" {
		commit = "N/A"
	}
	if buildDate == "" {
		buildDate = "N/A"
	}
	now := time.Now().UTC().Truncate(time.Second)
	exhausted := maxAttempts > 0 && attempts >= maxAttempts
	formatAttempt := func(value *time.Time) string {
		if value == nil {
			return "null"
		}
		return value.UTC().Format(time.RFC3339)
	}
	dbType, dbLocality := server.DatabaseHealthMetadata(cfg.Server.Database.Driver, cfg.Server.Database.URL)
	tagline := config.ResolveBrandingText(branding.Tagline, language, cfg.Server.I18N.DefaultLanguage)
	description := config.ResolveBrandingText(branding.Description, language, cfg.Server.I18N.DefaultLanguage)
	_, _ = fmt.Fprintf(w, "project.name: %s\nproject.tagline: %s\nproject.description: %s\nstatus: maintenance\nmaintenance.reason: database_connection\nmaintenance.message: %s\nmaintenance.since: %s\nmaintenance.self_healing.enabled: %t\nmaintenance.self_healing.exhausted: %t\nmaintenance.self_healing.attempts: %d\nmaintenance.self_healing.last_attempt: %s\nmaintenance.self_healing.next_attempt: %s\nversion: %s\ngo_version: %s\nbuild.commit: %s\nbuild.date: %s\nuptime: %s\nmode: %s\ndb_type: %s\ndb_locality: %s\ntimestamp: %s\nfeatures.tor: disabled\nfeatures.i2p: disabled\nfeatures.geoip: %s\nfeatures.cache.fallback: disabled\nfeatures.zipcodes: enabled\nchecks.database: error\nchecks.cache: ok\nchecks.disk: ok\nchecks.scheduler: ok\nchecks.data_zipcodes: ok\nstats.requests_total: 0\nstats.requests_24h: 0\nstats.active_connections: 1\nstats.zipcodes_total: 0\nstats.states_total: 0\n",
		branding.Title, tagline, description, message, since.UTC().Format(time.RFC3339), maxAttempts == 0 || attempts < maxAttempts, exhausted, attempts, formatAttempt(lastAttempt), map[bool]string{true: "null", false: formatAttempt(nextAttempt)}[exhausted], version, runtime.Version(), commit, buildDate, compactStartupDuration(time.Since(since)), mode.GetAppModeString(), dbType, dbLocality, now.Format(time.RFC3339), "active")
}

func waitForDatabaseWithNotifier(ctx context.Context, cfg *config.ServerConfig, address, ports string, prebound []net.Listener, listen func(string, string) (net.Listener, error), initialErr error, initialize func() (*database.DB, error), logf func(string, ...any), version, buildDate, commit string, maintenanceTLS *tls.Config, notify func(string, map[string]string)) (*database.DB, []*ConnectionDispatcher, error) {
	return waitForDatabaseWithRecovery(ctx, cfg, address, ports, prebound, listen, initialErr, initialize, logf, version, buildDate, commit, maintenanceTLS, notify, nil, nil)
}

func waitForDatabaseWithRecovery(ctx context.Context, cfg *config.ServerConfig, address, ports string, prebound []net.Listener, listen func(string, string) (net.Listener, error), initialErr error, initialize func() (*database.DB, error), logf func(string, ...any), version, buildDate, commit string, maintenanceTLS *tls.Config, notify func(string, map[string]string), ensureRecoveryState func() error, finishRecovery func() error) (*database.DB, []*ConnectionDispatcher, error) {
	if logf == nil {
		logf = log.Printf
	}
	since := time.Now().UTC().Truncate(time.Second)
	recoveryStateReady := ensureRecoveryState == nil
	if initialErr != nil {
		logf("ERROR database initialization failed: %s", redactNotificationError(initialErr.Error(), cfg))
		if ensureRecoveryState != nil {
			if stateErr := ensureRecoveryState(); stateErr != nil {
				logf("ERROR cannot persist maintenance recovery state; recovery remains blocked: %v", stateErr)
			} else {
				recoveryStateReady = true
			}
		}
		if ensureRecoveryState == nil {
			if err := logging.Audit(logging.AuditEvent{Event: "server.maintenance_entered", Category: "server", Severity: "error", ActorType: "system", Details: map[string]any{"reason": "database_connection"}, Source: "system", Success: false}); err != nil {
				logf("WARN could not record maintenance entry audit event: %v", err)
			}
		}
	}
	interval, err := time.ParseDuration(cfg.Server.Maintenance.SelfHealing.RetryInterval)
	if err != nil || interval <= 0 {
		interval = 30 * time.Second
	}
	maxAttempts := cfg.Server.Maintenance.SelfHealing.MaxAttempts
	var dispatchers []*ConnectionDispatcher
	var tlsListeners []bool
	if ports != "" {
		var firstBindErr error
		portValues := strings.Split(ports, ",")
		for i, value := range portValues {
			value = strings.TrimSpace(value)
			if httpsOnlyPortPair(ports, i) {
				tlsListeners = append(tlsListeners, false)
				dispatchers = append(dispatchers, nil)
				continue
			}
			isTLS := tlsListenerConfigured(cfg, ports, i)
			tlsListeners = append(tlsListeners, isTLS)
			if !tlsListenerUsable(isTLS, maintenanceTLS) {
				dispatchers = append(dispatchers, nil)
				continue
			}
			var listener net.Listener
			if i < len(prebound) && prebound[i] != nil {
				listener = prebound[i]
			} else {
				var err error
				listener, _, err = listenWithIPv4Fallback(listen, address, value)
				if err != nil {
					if firstBindErr == nil {
						firstBindErr = fmt.Errorf("%s:%s: %w", address, value, err)
					}
					logf("WARN server listener %s:%s is unavailable: %v", address, value, err)
					dispatchers = append(dispatchers, nil)
					continue
				}
			}
			dispatcher := NewConnectionDispatcher(listener)
			dispatchers = append(dispatchers, dispatcher)
		}
		if !hasConnectionDispatcher(dispatchers) {
			return nil, nil, fmt.Errorf("no server listener could be bound for address %s and ports %s: %w; check the listener address, port availability and bind permissions", address, ports, firstBindErr)
		}
	}
	attempts := 1
	lastAttempt := since
	nextAttempt := lastAttempt.Add(interval).Truncate(time.Second)
	for {
		if maxAttempts > 0 && attempts >= maxAttempts {
			if err := logging.Audit(logging.AuditEvent{Event: "server.self_healing_exhausted", Category: "server", Severity: "critical", ActorType: "system", Details: map[string]any{"reason": "database_connection", "attempts": attempts}, Source: "system", Success: false}); err != nil {
				logf("WARN could not record self-healing exhaustion audit event: %v", err)
			}
			if len(dispatchers) > 0 {
				for index, dispatcher := range dispatchers {
					if dispatcher == nil {
						continue
					}
					lease := dispatcher.Replace()
					last := lastAttempt
					tlsEnabled := index < len(tlsListeners) && tlsListeners[index]
					go func(l net.Listener, lastTry time.Time, isTLS bool) {
						serveListener := net.Listener(l)
						if isTLS {
							serveListener = tls.NewListener(l, maintenanceTLSConfig(maintenanceTLS))
						}
						_ = startupMaintenanceServer(cfg, startupMaintenanceHandler(cfg, cfg.Server.APIVersion, version, buildDate, commit, "Database recovery attempts are exhausted; restart the service after correcting the database.", since, attempts, maxAttempts, interval, &lastTry, nil)).Serve(serveListener)
					}(lease, last, tlsEnabled)
				}
			}
			if notify != nil {
				notify("maintenance_exhausted", map[string]string{"reason": "database_connection", "attempts": fmt.Sprint(attempts), "since": since.Format(time.RFC3339)})
			}
			<-ctx.Done()
			return nil, dispatchers, ctx.Err()
		}
		for index, dispatcher := range dispatchers {
			if dispatcher == nil {
				continue
			}
			lease := dispatcher.Replace()
			tlsEnabled := index < len(tlsListeners) && tlsListeners[index]
			go func(l net.Listener, n int, lastTry, nextTry time.Time, tlsEnabled bool) {
				h := startupMaintenanceHandler(cfg, cfg.Server.APIVersion, version, buildDate, commit, "The database is unavailable; startup is retrying connection and migrations.", since, n, maxAttempts, interval, &lastTry, &nextTry)
				serveListener := net.Listener(l)
				if tlsEnabled {
					serveListener = tls.NewListener(l, maintenanceTLSConfig(maintenanceTLS))
				}
				_ = startupMaintenanceServer(cfg, h).Serve(serveListener)
			}(lease, attempts, lastAttempt, nextAttempt, tlsEnabled)
		}
		if attempts == 1 && initialErr != nil && recoveryStateReady && notify != nil && cfg.Server.Maintenance.Notify.OnEnter && cfg.Server.Notifications.DatabaseError.Enabled {
			notify("database_error", map[string]string{"since": since.Format(time.RFC3339), "error": redactNotificationError(initialErr.Error(), cfg)})
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, dispatchers, ctx.Err()
		case <-timer.C:
		}
		var db *database.DB
		var initErr error
		if ensureRecoveryState != nil {
			initErr = ensureRecoveryState()
			recoveryStateReady = initErr == nil
		}
		if initErr == nil {
			db, initErr = initialize()
		}
		lastAttempt = time.Now().UTC().Truncate(time.Second)
		if initErr == nil {
			if finishRecovery != nil {
				if recoveryErr := finishRecovery(); recoveryErr != nil {
					if db != nil {
						_ = db.Close()
					}
					initErr = recoveryErr
				}
			}
		}
		if initErr == nil {
			elapsed := time.Since(since)
			if finishRecovery == nil {
				if err := logging.Audit(logging.AuditEvent{Event: "server.maintenance_exited", Category: "server", ActorType: "system", Details: map[string]any{"reason": "database_connection", "duration_seconds": int64(elapsed.Seconds())}, Source: "system", Success: true}); err != nil {
					logf("WARN could not record maintenance exit audit event: %v", err)
				}
			}
			if finishRecovery == nil && notify != nil && cfg.Server.Maintenance.Notify.OnExit {
				notify("maintenance_recovered", map[string]string{"reason": "database_connection", "duration": elapsed.Round(time.Second).String(), "duration_seconds": fmt.Sprint(int64(elapsed.Seconds()))})
			}
			return db, dispatchers, nil
		}
		attempts++
		nextAttempt = lastAttempt.Add(interval).Truncate(time.Second)
		logf("DEBUG database self-healing retry failed; another retry is scheduled when enabled")
	}
}

func hasConnectionDispatcher(dispatchers []*ConnectionDispatcher) bool {
	for _, dispatcher := range dispatchers {
		if dispatcher != nil {
			return true
		}
	}
	return false
}

func startupMaintenanceServer(cfg *config.ServerConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       ParseConfigDuration(cfg.Server.Limits.ReadTimeout, 30*time.Second),
		WriteTimeout:      ParseConfigDuration(cfg.Server.Limits.WriteTimeout, 30*time.Second),
		IdleTimeout:       ParseConfigDuration(cfg.Server.Limits.IdleTimeout, 120*time.Second),
	}
}

func maintenanceTLSConfig(configured *tls.Config) *tls.Config {
	if configured != nil {
		return configured.Clone()
	}
	return &tls.Config{MinVersion: tls.VersionTLS12}
}

func compactStartupDuration(duration time.Duration) string {
	if duration < time.Minute {
		return fmt.Sprintf("%ds", int64(duration/time.Second))
	}
	minutes := int64(duration / time.Minute)
	parts := make([]string, 0, 3)
	if days := minutes / 1440; days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
		minutes %= 1440
	}
	if hours := minutes / 60; hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
		minutes %= 60
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	return strings.Join(parts, " ")
}
