package app

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/notification"
	"github.com/apimgr/zipcodes/src/overlay"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
	"github.com/apimgr/zipcodes/src/svcmgr"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func schedulerNext(expression string, after time.Time, location *time.Location, fallback time.Duration) time.Time {
	next, err := scheduler.NextRun(expression, after, location)
	if err != nil {
		log.Printf("Warning: invalid scheduler expression %q: %v", expression, err)
		return after.Add(fallback)
	}
	return next
}

var RuntimeBuildEpoch = "0"

func resolveRuntimeAppPath(path string) (string, error) {
	resolved, err := paths.ResolveAppFileTarget(path)
	if err != nil {
		return "", err
	}
	if filepath.Clean(path) != filepath.Clean(resolved) {
		log.Printf("INFO: resolved app path %s -> %s", path, resolved)
	}
	return resolved, nil
}

func resolveRuntimeAppDirectory(path string) (string, error) {
	resolved, err := resolveRuntimeAppPath(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if os.IsNotExist(err) {
		return resolved, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect directory target %s: %w", resolved, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("directory path %s has mode %s, not a directory", resolved, info.Mode())
	}
	return resolved, nil
}

func resolveProjectPGPSecurityDir(configDir string) (string, error) {
	return resolveRuntimeAppDirectory(filepath.Join(configDir, "security"))
}

func readResolvedProjectPGPPublicKey(securityDir string) []byte {
	key, err := os.ReadFile(filepath.Join(securityDir, "pgp.pub.asc"))
	if err != nil {
		return nil
	}
	return key
}

func lockResolvedProjectPGP(securityDir string) (func(), error) {
	return projectsecurity.LockProjectPGP(securityDir)
}

func ensureOptionalRuntimeDirectory(path, feature string, createdDirectories *[]string, logf func(string, ...any)) bool {
	created, err := paths.EnsureDirWithCreated(path)
	if err != nil {
		if logf != nil {
			logf("WARN optional %s directory %q is unavailable for this run: %v", feature, path, err)
		}
		return false
	}
	if created && createdDirectories != nil {
		*createdDirectories = append(*createdDirectories, path)
	}
	return true
}

func resolveMaintenanceAppDirectories(configDir, dataDir string) (string, string, error) {
	resolvedConfigDir, err := resolveRuntimeAppDirectory(configDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve configuration directory: %w", err)
	}
	resolvedDataDir, err := resolveRuntimeAppDirectory(dataDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve data directory: %w", err)
	}
	return resolvedConfigDir, resolvedDataDir, nil
}

func loadMaintenanceConfig(configDir string) (*config.ServerConfig, error) {
	configPath, err := resolveRuntimeAppPath(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return nil, fmt.Errorf("resolve configuration file: %w", err)
	}
	return config.LoadFile(configPath)
}

func resolveRuntimeSQLiteURL(databaseURL string) (string, string, error) {
	if databaseURL == ":memory:" {
		return databaseURL, databaseURL, nil
	}
	sqlitePath := databaseURL
	fileURL := strings.HasPrefix(strings.ToLower(databaseURL), "file:")
	var parsed *url.URL
	if fileURL {
		var err error
		parsed, err = url.Parse(databaseURL)
		if err != nil || parsed.Path == "" {
			return "", "", fmt.Errorf("invalid SQLite file URL")
		}
		sqlitePath = parsed.Path
	}
	resolved, err := paths.ResolveAppFileTarget(sqlitePath)
	if err != nil {
		return "", "", fmt.Errorf("resolve SQLite database target %s: %w", sqlitePath, err)
	}
	if fileURL {
		parsed.Path = resolved
		parsed.RawPath = ""
		databaseURL = parsed.String()
	} else {
		databaseURL = resolved
	}
	return databaseURL, resolved, nil
}

func decodeAtRestEncryptionKey(value string) ([]byte, error) {
	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("key must be a 32-byte hex value")
	}
	return key, nil
}

func RegisterLogRotationTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, manager *logging.Manager) {
	const taskName = "log_rotation"
	s.RemoveTask(taskName)
	task, exists := cfg.Server.Scheduler.Tasks[taskName]
	if !exists || strings.TrimSpace(task.Schedule) == "" {
		task = config.ScheduledTaskConfig{Enabled: true, Schedule: "0 0 * * *"}
	}
	task.Enabled = true
	interval := 24 * time.Hour
	location := time.UTC
	next, scheduleErr := scheduler.NextRun(task.Schedule, time.Now(), location)
	if scheduleErr != nil {
		log.Printf("Warning: invalid scheduler.%s.schedule %q; using 0 0 * * *", taskName, task.Schedule)
		task.Schedule = "0 0 * * *"
		next, _ = scheduler.NextRun(task.Schedule, time.Now(), location)
	}
	if db != nil {
		if state, found, err := db.GetScheduledTask(taskName); err == nil && found && state.Schedule == task.Schedule && (state.LastStatus == "interrupted" || state.NextRun.After(time.Now())) {
			next = state.NextRun
		}
	}
	catchUp := parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
	if !next.After(time.Now()) && time.Since(next) > catchUp {
		next, _ = scheduler.NextRun(task.Schedule, time.Now(), location)
	}
	if db != nil {
		if err := db.SaveScheduledTaskWithSchedule(taskName, task.Schedule, next, true); err != nil {
			log.Printf("WARN could not persist log rotation schedule: %v", err)
		}
	}
	if !task.Enabled {
		return
	}
	s.AddTaskScheduleContext(taskName, interval, next, func(after time.Time) time.Time {
		next, err := scheduler.NextRun(task.Schedule, after, location)
		if err != nil {
			return after.Add(interval)
		}
		return next
	}, schedulerTaskTimeout(cfg, taskName), func(ctx context.Context) error {
		started := time.Now()
		err := ctx.Err()
		if err == nil {
			err = manager.RotateDueContext(ctx)
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		finished := time.Now()
		if db != nil {
			if saveErr := db.SaveScheduledTaskWithScheduleContext(ctx, taskName, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); saveErr != nil {
				logSchedulerf("WARN could not persist log rotation schedule: %v", saveErr)
			}
			if runErr := db.RecordScheduledTaskRunContext(ctx, taskName, started, finished, err); runErr != nil {
				logSchedulerf("WARN could not persist log rotation task history: %v", runErr)
			}
		}
		return err
	})
}

func RegisterTokenCleanupTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
	const name = "token_cleanup"
	if s == nil || db == nil || cfg == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 15m"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule {
		next = state.NextRun
	}
	catchUp := parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
	if !next.After(now) && now.Sub(next) > catchUp {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		log.Printf("WARN could not persist %s schedule: %v", name, err)
	}
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		current := config.Get()
		captchaDeleted, runErr := db.CleanupExpiredCaptchaChallenges(ctx, started)
		var ownersDeleted int64
		if runErr == nil && current.Server.Tokens.IdlePurgeDays > 0 {
			ownersDeleted, runErr = db.PurgeIdleOwners(ctx, started.AddDate(0, 0, -current.Server.Tokens.IdlePurgeDays))
		}
		finished := time.Now()
		if saveErr := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); saveErr != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s schedule: %w", name, saveErr)
		}
		if historyErr := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); historyErr != nil && runErr == nil {
			runErr = fmt.Errorf("persist %s history: %w", name, historyErr)
		}
		if runErr == nil && (captchaDeleted > 0 || ownersDeleted > 0) {
			logSchedulerf("DEBUG token cleanup removed %d expired captcha challenges and %d idle owners", captchaDeleted, ownersDeleted)
		}
		return runErr
	})
}

func SetBuildMetadata(version, buildEpoch string) {
	SetRuntimeVersion(version)
	RuntimeBuildEpoch = buildEpoch
}

func ResolvePIDFilePath(flagValue, envValue, defaultValue string) string {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value
	}
	if value := strings.TrimSpace(envValue); value != "" {
		return value
	}
	return defaultValue
}

func ResolveDirectoryPath(flagValue, environmentValue, configValue, defaultValue string) string {
	for _, value := range []string{flagValue, environmentValue, configValue, defaultValue} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func writePIDFileOrWarn(path string, systemMode bool, write func(string, bool) error, warn func(string, ...any)) (bool, error) {
	if err := write(path, systemMode); err != nil {
		if errors.Is(err, paths.ErrAlreadyRunning) {
			return false, err
		}
		warn("WARN failed to acquire server PID file %s; continuing without PID tracking: %v", path, err)
		return false, nil
	}
	return true, nil
}

func cleanupBackupWriteProbe(name string, close func() error, remove func(string) error, warn func(string, ...any)) {
	if err := close(); err != nil {
		warn("WARN could not close backup write probe in %s: %v", filepath.Dir(name), err)
	}
	if err := remove(name); err != nil {
		warn("WARN could not remove backup write probe %s: %v", name, err)
	}
}

func createPrivateStartupDirectories(directories []string, create func(string, os.FileMode) error, warn func(string, ...any)) {
	for _, directory := range directories {
		if strings.TrimSpace(directory) == "" {
			continue
		}
		if err := create(directory, 0o700); err != nil {
			warn("WARN private startup directory %s is unavailable; dependent features may be degraded: %v", filepath.Base(directory), err)
		}
	}
}

func redactNotificationError(message string, cfg *config.ServerConfig) string {
	if cfg == nil {
		return message
	}
	secrets := []string{
		cfg.Secrets.Server.Token,
		cfg.Secrets.Server.Security.EncryptionKey,
		cfg.Secrets.Server.Notifications.Email.SMTP.Password,
		cfg.Secrets.Backup.Encryption.Password,
		cfg.Secrets.Server.Database.Token,
	}
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return message
}

func resolvedSSLDomains(certificateDomains []string) []string {
	var values []string
	if len(certificateDomains) > 0 {
		values = append(values, certificateDomains...)
	} else {
		environmentDomains := cleanSSLDomains(strings.Split(os.Getenv("DOMAIN"), ","))
		fqdn := ""
		if len(environmentDomains) > 0 {
			fqdn = environmentDomains[0]
		} else {
			fqdn = server.GetFQDN(paths.ProjectName)
		}
		if fqdn != "" {
			values = append(values, fqdn)
		}
		values = append(values, environmentDomains...)
	}
	return cleanSSLDomains(values)
}

func cleanSSLDomains(values []string) []string {
	seen := map[string]bool{}
	var domains []string
	for _, item := range values {
		item = strings.TrimSpace(item)
		item = strings.TrimSpace(strings.TrimSuffix(item, "."))
		if item != "" && !seen[strings.ToLower(item)] {
			seen[strings.ToLower(item)] = true
			domains = append(domains, item)
		}
	}
	return domains
}

func toSSLManagerConfig(cfg *config.ServerConfig, configDir string, db *database.DB) sslmanager.Config {
	sslCfg := cfg.Server.SSL
	sslDir := filepath.Join(configDir, "ssl")
	resolve := func(value string) string {
		if value == "" || filepath.IsAbs(value) {
			return value
		}
		return filepath.Join(sslDir, value)
	}
	key, _ := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	le := sslCfg.LetsEncrypt
	credentials := make(map[string]string, len(le.DNSCredentials))
	for name, value := range le.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" || name == "RFC2136_TSIG_FILE" {
			continue
		}
		credentials[name] = value
	}
	return sslmanager.Config{
		Enabled: sslCfg.Enabled, ProjectName: "zipcodes", Cert: resolve(sslCfg.Cert), Key: resolve(sslCfg.Key),
		CertPath: sslDir, MinVersion: sslCfg.MinVersion,
		LetsEncrypt: sslmanager.LetsEncryptConfig{
			Enabled: le.Enabled, Email: le.Email, Challenge: le.Challenge, Staging: le.Staging,
			DNSProvider: le.DNSProvider, DNSCredentials: credentials, EncryptionKey: key,
			PersistCreds: config.PersistDNSCredentials,
			OnDNSValidated: func(at time.Time) error {
				if db == nil {
					return errors.New("database is unavailable")
				}
				return db.SetAppSecret("dns_validated_at", at.UTC().Format(time.RFC3339))
			},
			OnDNSChanged: func() {
				if db == nil {
					return
				}
				if err := db.DeleteAppSecret("dns_validated_at"); err != nil {
					log.Printf("clear DNS credential validation state: %v", err)
				}
			},
			OnCertificate: func(event sslmanager.CertificateEvent) {
				if db == nil {
					log.Printf("certificate audit deferred until the database is available")
					return
				}
				details := map[string]any{"domain": event.Domain, "subject": event.Subject}
				if !event.NotAfter.IsZero() {
					details["not_after"] = event.NotAfter.UTC().Format(time.RFC3339)
				}
				if err := db.RecordAuditEvent("ssl", event.Type, "", "certificate", event.Domain, details, event.Type != "config.ssl_renewal_failed"); err != nil {
					log.Printf("record certificate audit event: %v", err)
				}
			},
		},
	}
}

func startupMaintenanceTLS(cfg *config.ServerConfig, configDir, ports string) (*tls.Config, error) {
	if cfg == nil {
		return nil, nil
	}
	requested := false
	for index := range strings.Split(strings.TrimSpace(ports), ",") {
		requested = requested || tlsListenerConfigured(cfg, ports, index)
	}
	if !requested {
		return nil, nil
	}
	domains := resolvedSSLDomains(cfg.Server.SSL.LetsEncrypt.Domains)
	if len(domains) == 0 {
		return nil, errors.New("TLS maintenance listener has no configured hostname")
	}
	managerConfig := toSSLManagerConfig(cfg, configDir, nil)
	managerConfig.Enabled = true
	manager := sslmanager.NewManager(managerConfig)
	if err := manager.ReloadCertificates(domains); err != nil && !cfg.Server.SSL.LetsEncrypt.Enabled {
		return nil, err
	}
	return manager.GetTLSConfig(domains)
}

func registerSecurityCleanupTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string) {
	const name = "security_cleanup"
	interval := 24 * time.Hour
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "30 3 * * *"
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	nextRun := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, stateErr := db.GetScheduledTask(name); stateErr == nil && exists && state.Schedule == task.Schedule {
		nextRun = state.NextRun
	}
	catchUp := parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
	if !nextRun.After(now) && now.Sub(nextRun) > catchUp {
		nextRun = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, nextRun, true); err != nil {
		log.Printf("Warning: could not persist security cleanup schedule: %v", err)
	}
	s.AddTaskScheduleContext(name, interval, nextRun, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		releasePGP, lockErr := projectsecurity.LockProjectPGPContext(ctx, securityDir)
		if lockErr != nil {
			return lockErr
		}
		defer releasePGP()
		started := time.Now()
		retentionDays := 365
		if current := config.Get(); current != nil && current.Server.Security.Reports.RetentionDays > 0 {
			retentionDays = current.Server.Security.Reports.RetentionDays
		}
		deleted, cleanupErr := db.CleanupSecurityReports(ctx, time.Now().UTC().AddDate(0, 0, -retentionDays))
		currentConfig := config.Get()
		if cleanupErr == nil {
			auditDeleted, auditErr := cleanupAuditLogMirror(ctx, db, currentConfig, time.Now().UTC())
			cleanupErr = auditErr
			if cleanupErr == nil && auditDeleted > 0 {
				logSchedulerf("INFO security cleanup removed %d expired audit mirror rows", auditDeleted)
			}
		}
		if cleanupErr == nil {
			cleanupErr = cleanupExpiredHMACPreviousSecrets(ctx, db, time.Now().UTC())
		}
		if cleanupErr == nil {
			cleanupErr = cleanupRetiredPGPKey(securityDir, time.Now().UTC())
		}
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil {
			logSchedulerf("WARN could not persist security cleanup schedule: %v", err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, cleanupErr); err != nil {
			logSchedulerf("WARN could not persist security cleanup history: %v", err)
		}
		if cleanupErr != nil {
			return cleanupErr
		}
		if deleted > 0 {
			logSchedulerf("INFO security cleanup removed %d expired closed reports", deleted)
		}
		return nil
	})
}

func auditMirrorRetentionCutoff(cfg *config.ServerConfig, now time.Time) (time.Time, bool) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	now = now.UTC()
	keep := strings.ToLower(strings.TrimSpace(cfg.Server.Logs.Audit.Keep))
	if keep == "" {
		keep = strings.ToLower(strings.TrimSpace(cfg.Server.Logs.Defaults.Keep))
	}
	if keep == "forever" {
		return time.Time{}, false
	}

	cutoff := now.AddDate(0, 0, -90)
	if count, err := strconv.Atoi(keep); err == nil && count >= 0 {
		keep = ""
	} else if schedule, value, ok := strings.Cut(keep, ":"); ok {
		count, parseErr := strconv.Atoi(value)
		if parseErr == nil && count >= 0 {
			switch schedule {
			case "weekly":
				cutoff = now.AddDate(0, 0, -7*count)
			case "monthly":
				cutoff = now.AddDate(0, -count, 0)
			}
		}
	} else if len(keep) > 1 {
		count, parseErr := strconv.Atoi(keep[:len(keep)-1])
		if parseErr == nil && count >= 0 {
			switch keep[len(keep)-1] {
			case 'd':
				cutoff = now.AddDate(0, 0, -count)
			case 'w':
				cutoff = now.AddDate(0, 0, -7*count)
			case 'm':
				cutoff = now.AddDate(0, -count, 0)
			}
		}
	}

	if years, _ := complianceAuditRetentionMinimum(cfg); years > 0 {
		complianceCutoff := now.AddDate(-years, 0, 0)
		if complianceCutoff.Before(cutoff) {
			cutoff = complianceCutoff
		}
	}
	return cutoff, true
}

func cleanupAuditLogMirror(ctx context.Context, db *database.DB, cfg *config.ServerConfig, now time.Time) (int64, error) {
	cutoff, prune := auditMirrorRetentionCutoff(cfg, now)
	if !prune {
		return 0, nil
	}
	return db.CleanupAuditLogMirror(ctx, cutoff)
}

func registerCookieKeyRotationTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
	const name = "cookie_key_rotation"
	if s == nil || db == nil || cfg == nil {
		return
	}
	s.RemoveTask(name)
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "20 3 * * *"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule {
		next = state.NextRun
	}
	if !next.After(now) && now.Sub(next) > parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour) {
		next = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, next, true); err != nil {
		logSchedulerf("WARN could not persist %s schedule: %v", name, err)
	}
	s.SetNextRunHandlerContext(name, func(ctx context.Context, nextRun time.Time) {
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, nextRun, true); err != nil {
			logSchedulerf("WARN could not persist %s next run: %v", name, err)
		}
	})
	s.AddTaskScheduleContext(name, interval, next, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		now := time.Now().UTC()
		if err := rotateDueCookieSigningKey(ctx, db, now); err != nil {
			return err
		}
		if db.IsDegraded() {
			return nil
		}
		if err := rotateDueHMACSecrets(ctx, db, now, false); err != nil {
			return err
		}
		return refreshCSRFSecretKeysContext(ctx, db, now)
	})
}

func registerPGPKeyserverRetryTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string) {
	const name = "keyserver_retry"
	interval := 15 * time.Minute
	task := cfg.Server.Scheduler.Tasks[name]
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "@every 15m"
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	nextRun := schedulerNext(task.Schedule, now, location, interval)
	if state, exists, err := db.GetScheduledTask(name); err == nil && exists && state.Schedule == task.Schedule {
		nextRun = state.NextRun
	}
	catchUp := parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
	if !nextRun.After(now) && now.Sub(nextRun) > catchUp {
		nextRun = schedulerNext(task.Schedule, now, location, interval)
	}
	if err := db.SaveScheduledTaskWithSchedule(name, task.Schedule, nextRun, true); err != nil {
		log.Printf("Warning: could not persist keyserver retry schedule: %v", err)
	}
	s.AddTaskScheduleContext(name, interval, nextRun, func(after time.Time) time.Time {
		return schedulerNext(task.Schedule, after, location, interval)
	}, schedulerTaskTimeout(cfg, name), func(ctx context.Context) error {
		started := time.Now()
		var runErr error
		if _, err := os.Stat(filepath.Join(securityDir, "pgp.pub.asc")); err == nil {
			current := config.Get()
			runErr = publishProjectKeyservers(ctx, current, securityDir, db)
		} else if !os.IsNotExist(err) {
			runErr = fmt.Errorf("inspect project PGP key: %w", err)
		}
		finished := time.Now()
		if err := db.SaveScheduledTaskWithScheduleContext(ctx, name, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil {
			logSchedulerf("WARN could not persist keyserver retry schedule: %v", err)
		}
		if err := db.RecordScheduledTaskRunContext(ctx, name, started, finished, runErr); err != nil {
			logSchedulerf("WARN could not persist keyserver retry history: %v", err)
		}
		return runErr
	})
}

func cleanupRetiredPGPKey(securityDir string, now time.Time) error {
	path := filepath.Join(securityDir, "pgp.priv.old.asc.enc")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect retired PGP key: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("inspect retired PGP key: expected a regular file")
	}
	if now.Sub(info.ModTime()) < 30*24*time.Hour {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove expired retired PGP key: %w", err)
	}
	return nil
}

func registerSSLRenewalTask(s *scheduler.Scheduler, manager *sslmanager.Manager, domains []string, cfg *config.ServerConfig, db *database.DB, notificationManagers ...*notification.Manager) {
	registerSSLRenewalTaskWithReset(s, manager, domains, cfg, db, false, notificationManagers...)
}

func registerSSLRenewalTaskWithReset(s *scheduler.Scheduler, manager *sslmanager.Manager, domains []string, cfg *config.ServerConfig, db *database.DB, resetPersistedNextRun bool, notificationManagers ...*notification.Manager) {
	const defaultSchedule = "0 3 * * *"
	if s == nil {
		return
	}
	var notificationManager *notification.Manager
	if len(notificationManagers) > 0 {
		notificationManager = notificationManagers[0]
	}
	s.RemoveTask("ssl_renewal")
	var task config.ScheduledTaskConfig
	timezone := ""
	catchUpWindow := time.Hour
	if cfg != nil {
		task = cfg.Server.Scheduler.Tasks["ssl_renewal"]
		timezone = cfg.Server.Scheduler.Timezone
		catchUpWindow = parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
	}
	schedule := strings.TrimSpace(task.Schedule)
	if schedule == "" {
		schedule = defaultSchedule
	}
	if _, err := scheduler.NextRun(schedule, time.Now(), schedulerLocation(timezone)); err != nil {
		log.Printf("Warning: invalid scheduler.ssl_renewal.schedule %q; using %s", schedule, defaultSchedule)
		schedule = defaultSchedule
	}
	interval := scheduledInterval(schedule)
	location := schedulerLocation(timezone)
	now := time.Now()
	nextRun := schedulerNext(schedule, now, location, interval)
	if db != nil && !resetPersistedNextRun {
		if state, exists, stateErr := db.GetScheduledTask("ssl_renewal"); stateErr == nil && exists && state.Schedule == schedule && state.Enabled {
			nextRun = state.NextRun
		}
	}
	if !nextRun.After(now) && now.Sub(nextRun) > catchUpWindow {
		nextRun = schedulerNext(schedule, now, location, interval)
	}
	if db != nil {
		if err := db.SaveScheduledTaskWithSchedule("ssl_renewal", schedule, nextRun, true); err != nil {
			log.Printf("Warning: could not persist SSL renewal schedule: %v", err)
		}
	}
	s.AddTaskScheduleContext("ssl_renewal", interval, nextRun, func(after time.Time) time.Time { return schedulerNext(schedule, after, location, interval) }, schedulerTaskTimeout(cfg, "ssl_renewal"), func(ctx context.Context) error {
		if manager == nil {
			return nil
		}
		started := time.Now()
		if certificate, ok := manager.Status(); ok {
			if days, warn, email := sslExpiryNoticeDays(certificate.NotAfter, started); warn {
				domain := certificate.Domain
				if domain == "" && len(domains) > 0 {
					domain = domains[0]
				}
				expiryDate := certificate.NotAfter.UTC().Format(time.RFC3339)
				logSchedulerf("WARN ssl.expiring domain=%q expires_in_days=%d expiry_date=%q", domain, days, expiryDate)
				if email && cfg != nil && cfg.Server.Notifications.Email.Events.SSLExpiring {
					SendOperatorNotificationContext(ctx, notificationManager, cfg, "ssl_expiring", map[string]string{
						"certificate_domain": domain,
						"expires_in":         strconv.Itoa(days),
						"expiry_date":        expiryDate,
					}, 5*time.Second)
				}
			}
		}
		renewed, runErr := manager.RenewIfNeeded(ctx, domains, started)
		if renewed && runErr == nil {
			certificate, ok := manager.Status()
			domain, validUntil := "", "unknown"
			if ok {
				domain = certificate.Domain
				if !certificate.NotAfter.IsZero() {
					validUntil = certificate.NotAfter.UTC().Format(time.RFC3339)
				}
			}
			if domain == "" && len(domains) > 0 {
				domain = domains[0]
			}
			logSchedulerf("INFO ssl.renewed domain=%q valid_until=%q", domain, validUntil)
			if cfg != nil && cfg.Server.Notifications.Email.Events.SSLRenewed {
				SendOperatorNotificationContext(ctx, notificationManager, cfg, "ssl_renewed", map[string]string{
					"certificate_domain": domain,
					"valid_until":        validUntil,
				}, 5*time.Second)
			}
		}
		finished := time.Now()
		if db != nil {
			if err := db.SaveScheduledTaskWithScheduleContext(ctx, "ssl_renewal", schedule, schedulerNext(schedule, finished, location, interval), true); err != nil {
				logSchedulerf("WARN persist SSL renewal schedule: %v", err)
			}
			if err := db.RecordScheduledTaskRunContext(ctx, "ssl_renewal", started, finished, runErr); err != nil {
				logSchedulerf("WARN persist SSL renewal task history: %v", err)
			}
		}
		return runErr
	})
}

func sslExpiryNoticeDays(notAfter, now time.Time) (int, bool, bool) {
	if notAfter.IsZero() || !notAfter.After(now) {
		return 0, false, false
	}
	days := int(math.Ceil(notAfter.Sub(now).Hours() / 24))
	switch days {
	case 30, 14:
		return days, true, false
	case 7, 3, 1:
		return days, true, true
	default:
		return days, false, false
	}
}

func nextDailyRun(after time.Time, location *time.Location) time.Time {
	local := after.In(location)
	next := time.Date(local.Year(), local.Month(), local.Day(), 3, 0, 0, 0, location)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func torConfigFromConfig(cfg config.TorConfig) overlay.TorConfig {
	return overlay.TorConfig{
		Binary: cfg.Binary, StartupTimeout: 60, BootstrapTimeout: 180,
		UseNetwork: cfg.Outbound, MaxCircuits: 32, CircuitTimeout: 60,
		SafeLogging: true, MaxStreamsPerCircuit: 100,
		CloseCircuitOnStreamLimit: true, BandwidthRate: "1 MB",
		BandwidthBurst: "2 MB", MaxMonthlyBandwidth: "100 GB",
		NumIntroPoints: 3, VirtualPort: 80,
	}
}

func initializeGeoIP(dataDir string) error {
	geoipDir := filepath.Join(dataDir, "security", "geoip")
	return initializeGeoIPInDir(geoipDir)
}

func initializeGeoIPInDir(geoipDir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return initializeGeoIPContextAt(ctx, geoipDir, geoip.DatabasesExistInDirFor, geoip.DownloadSelectedDatabasesContext, geoip.GetDatabasePathsInDir, geoip.Initialize)
}

func initializeGeoIPAt(geoipDir string, databasesExist func(string, bool, bool, bool) bool, download func(string, bool, bool, bool) (*geoip.DatabaseFiles, error), getPaths func(string) *geoip.DatabaseFiles, initialize func(string, string, string, string) error) error {
	return initializeGeoIPContextAt(context.Background(), geoipDir, databasesExist,
		func(ctx context.Context, directory string, city, country, asn bool) (*geoip.DatabaseFiles, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return download(directory, city, country, asn)
		}, getPaths, initialize)
}

func initializeGeoIPContextAt(ctx context.Context, geoipDir string, databasesExist func(string, bool, bool, bool) bool, download func(context.Context, string, bool, bool, bool) (*geoip.DatabaseFiles, error), getPaths func(string) *geoip.DatabaseFiles, initialize func(string, string, string, string) error) error {
	var downloadErr error
	// Check if databases already exist
	if !databasesExist(geoipDir, true, true, true) {
		log.Println("GeoIP databases not found. Downloading from ip-location-db...")

		// Download databases
		dbFiles, err := download(ctx, geoipDir, true, true, true)
		downloadErr = err

		if dbFiles != nil {
			log.Printf("GeoIP database downloads completed:")
			if dbFiles.CityIPv4DB != "" {
				log.Printf("  - City IPv4: %s", dbFiles.CityIPv4DB)
			}
			if dbFiles.CityIPv6DB != "" {
				log.Printf("  - City IPv6: %s", dbFiles.CityIPv6DB)
			}
			if dbFiles.CountryDB != "" {
				log.Printf("  - Country: %s", dbFiles.CountryDB)
			}
			if dbFiles.ASNDB != "" {
				log.Printf("  - ASN: %s", dbFiles.ASNDB)
			}
		}
	} else {
		log.Println("Found existing GeoIP databases")
	}

	// Get database paths
	dbPaths := getPaths(geoipDir)

	// Initialize GeoIP with all built-in database categories.
	initializeErr := initialize(dbPaths.CityIPv4DB, dbPaths.CityIPv6DB, dbPaths.CountryDB, dbPaths.ASNDB)
	if downloadErr != nil {
		downloadErr = fmt.Errorf("failed to download databases: %w", downloadErr)
	}
	if initializeErr != nil {
		initializeErr = fmt.Errorf("failed to initialize GeoIP: %w", initializeErr)
	}
	return errors.Join(downloadErr, initializeErr)
}

// checkServerStatus checks if the server is running and healthy
// Returns exit code: 0 = healthy, 1 = unhealthy

func registerUpdateTask(s *scheduler.Scheduler, cfg *config.ServerConfig, dataDir string, elevated bool, db *database.DB, restart chan<- struct{}, baseInstaller updatepkg.Installer) {
	const taskName = "update_check"
	s.RemoveTask(taskName)
	task, exists := cfg.Server.Scheduler.Tasks[taskName]
	if !exists {
		task = config.ScheduledTaskConfig{Enabled: true, Schedule: "0 6 * * *"}
	}
	if strings.TrimSpace(task.Schedule) == "" {
		task.Schedule = "0 6 * * *"
	}
	interval := scheduledInterval(task.Schedule)
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	location := schedulerLocation(cfg.Server.Scheduler.Timezone)
	now := time.Now()
	next := schedulerNext(task.Schedule, now, location, interval)
	if !task.Enabled {
		if db != nil {
			if err := db.SaveScheduledTaskWithSchedule(taskName, task.Schedule, next, false); err != nil {
				log.Printf("Warning: could not persist disabled update schedule: %v", err)
			}
		}
		return
	}
	if db != nil {
		if state, exists, err := db.GetScheduledTask(taskName); err != nil {
			log.Printf("Warning: could not load update schedule state: %v", err)
		} else if exists && state.Enabled && state.Schedule == task.Schedule {
			next = state.NextRun
		}
		catchUp := parseConfigDuration(cfg.Server.Scheduler.CatchUpWindow, time.Hour)
		if !next.After(now) && now.Sub(next) > catchUp {
			next = schedulerNext(task.Schedule, now, location, interval)
		}
		if err := db.SaveScheduledTaskWithSchedule(taskName, task.Schedule, next, true); err != nil {
			log.Printf("Warning: could not persist update schedule: %v", err)
		}
	}
	s.AddTaskScheduleContext(taskName, interval, next, func(after time.Time) time.Time { return schedulerNext(task.Schedule, after, location, interval) }, schedulerTaskTimeout(cfg, taskName), func(parent context.Context) error {
		started := time.Now()
		var taskErr error
		defer func() {
			finished := time.Now()
			if db != nil {
				if err := db.SaveScheduledTaskWithScheduleContext(parent, taskName, task.Schedule, schedulerNext(task.Schedule, finished, location, interval), true); err != nil {
					logSchedulerf("WARN could not persist update schedule: %v", err)
				}
				if err := db.RecordScheduledTaskRunContext(parent, taskName, started, finished, taskErr); err != nil {
					logSchedulerf("WARN could not persist update task history: %v", err)
				}
			}
		}()
		current := config.Get().Server.Update
		installer := baseInstaller
		installer.CurrentVersion = RuntimeVersion
		installer.BuildEpoch = runtimeBuildEpoch()
		installer.StartedElevated = elevated
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		defer cancel()
		release, err := installer.Check(ctx, current.Branch, current.DeferDays, true, time.Now())
		if err != nil {
			taskErr = recordUpdateCheckAttemptContext(ctx, db, current.Branch, RuntimeVersion, nil, err, time.Now().UTC())
			logSchedulerf("ERROR update.failed: %v", err)
			updatepkg.EmitEventContext(ctx, updatepkg.Event{Name: "update_failed", Reason: redactNotificationError(err.Error(), config.Get())})
			return taskErr
		}
		if err := recordUpdateCheckAttemptContext(ctx, db, current.Branch, RuntimeVersion, release, nil, time.Now().UTC()); err != nil {
			taskErr = fmt.Errorf("persist successful update check: %w", err)
			return taskErr
		}
		if release == nil {
			return nil
		}
		notice, noticeErr := installer.FirstNotice(release.Tag)
		if noticeErr != nil {
			logSchedulerf("WARN update notification marker could not be stored: %v", noticeErr)
			notice = true
		}
		if notice {
			logSchedulerf("WARN update available: %s (run zipcodes --update yes to install)", release.Tag)
			updatepkg.EmitEventContext(ctx, updatepkg.Event{Name: "update_available", Version: release.Tag})
			recordUpdateAuditContext(ctx, db, "update.available", release.Tag, map[string]any{"version": release.Tag}, true)
		}
		if !current.AutoInstall {
			return nil
		}
		if installer.FailedVersion() == release.Tag {
			return nil
		}
		if !elevated || runtime.GOOS == "windows" {
			if notice {
				logSchedulerf("INFO update.install_skipped: version=%s reason=not_elevated; run zipcodes --update yes from an elevated prompt", release.Tag)
				recordUpdateAuditContext(ctx, db, "update.install_skipped", release.Tag, map[string]any{"version": release.Tag, "reason": "not_elevated"}, false)
			}
			return nil
		}
		if err := installer.Stage(ctx, *release); err != nil {
			if markErr := installer.MarkFailure(release.Tag); markErr != nil {
				err = errors.Join(err, fmt.Errorf("persist failed update version: %w", markErr))
			}
			taskErr = err
			logSchedulerf("ERROR update.failed: %v", err)
			updatepkg.EmitEventContext(ctx, updatepkg.Event{Name: "update_failed", Version: release.Tag, Reason: redactNotificationError(err.Error(), config.Get())})
			recordUpdateAuditContext(ctx, db, "update.failed", release.Tag, map[string]any{"version": release.Tag}, false)
			return err
		}
		recordUpdateAuditContext(ctx, db, "update.staged", release.Tag, map[string]any{"version": release.Tag}, true)
		updatepkg.EmitEventContext(ctx, updatepkg.Event{Name: "update_staged", Version: release.Tag})
		if !supportsUpdateSupervisor() {
			logSchedulerf("INFO update.staged: version=%s; restart zipcodes to apply", release.Tag)
			return nil
		}
		select {
		case restart <- struct{}{}:
		default:
		}
		return nil
	})
}

func runtimeBuildEpoch() int64 {
	epoch, err := strconv.ParseInt(RuntimeBuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

func recordUpdateAudit(db *database.DB, action, release string, details map[string]any, success bool) {
	recordUpdateAuditContext(context.Background(), db, action, release, details, success)
}

func recordUpdateAuditContext(ctx context.Context, db *database.DB, action, release string, details map[string]any, success bool) {
	if db == nil {
		return
	}
	if err := db.RecordAuditEventFromSourceContext(ctx, "update", action, "", "", "release", release, details, success); err != nil {
		logSchedulerf("WARN could not record update audit event action=%s", action)
	}
}

func deliverPendingInstalledUpdate(ctx context.Context, db *database.DB, installer updatepkg.Installer) error {
	previous, version, found, err := installer.PendingInstalledEventVersions()
	if err != nil || !found {
		return err
	}
	if version == installer.CurrentVersion {
		if db == nil {
			return errors.New("database is unavailable for installed-update audit")
		}
		details := map[string]any{
			"previous_version": previous,
			"new_version":      version,
			"operation_id":     "update-installed:" + version,
		}
		if err := db.RecordAuditEventFromSourceContext(ctx, "update", "update.installed", "", "", "release", version, details, true); err != nil {
			return fmt.Errorf("record installed-update audit event: %w", err)
		}
	}
	if _, err := installer.EmitPendingInstalledEvent(); err != nil {
		return fmt.Errorf("deliver installed-update notification: %w", err)
	}
	return nil
}

func deliverPendingWindowsUpdateFailure(ctx context.Context, db *database.DB, installer updatepkg.Installer, cfg *config.ServerConfig) error {
	record, found, err := installer.PendingWindowsHelperFailure()
	if err != nil || !found {
		return err
	}
	if db == nil {
		return errors.New("database is unavailable for Windows update failure audit")
	}
	reason := redactNotificationError(record.Reason, cfg)
	details := map[string]any{
		"stage":        record.FailureStage,
		"reason":       reason,
		"operation_id": "update-helper-failed:" + record.Version,
	}
	if err := db.RecordAuditEventFromSourceContext(ctx, "update", "update.failed", "", "", "release", record.Version, details, false); err != nil {
		return fmt.Errorf("record Windows update failure audit event: %w", err)
	}
	updatepkg.EmitEvent(updatepkg.Event{
		Name: "update_failed", Version: record.Version,
		FailureStage: record.FailureStage, Reason: reason,
	})
	if err := installer.AcknowledgeWindowsHelperFailure(); err != nil {
		return fmt.Errorf("acknowledge Windows update failure: %w", err)
	}
	return nil
}

func deliverPendingWindowsRollbackNotices(installer updatepkg.Installer, cfg *config.ServerConfig) error {
	records, err := installer.PendingWindowsRollbackNotices()
	if err != nil {
		return err
	}
	for _, record := range records {
		reason := redactNotificationError(record.Reason, cfg)
		updatepkg.EmitEvent(updatepkg.Event{
			Name: "update_failed", Version: record.AttemptedVersion,
			PreviousVersion: record.PreviousVersion, FailureStage: record.FailureStage,
			Reason: reason,
		})
		if err := installer.AcknowledgeWindowsRollbackNotice(record.AttemptedVersion); err != nil {
			return fmt.Errorf("acknowledge Windows update rollback notice: %w", err)
		}
	}
	return nil
}

func waitForWindowsUpdateFinalization(installer updatepkg.Installer, db *database.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		pending, err := installer.PendingStateExists()
		if err != nil {
			log.Printf("WARN Windows update finalization state could not be checked")
			return
		}
		if !pending {
			if err := deliverPendingInstalledUpdate(context.Background(), db, installer); err != nil {
				log.Printf("WARN finalized Windows update notification remains pending: %v", err)
			}
			return
		}
		select {
		case <-ctx.Done():
			log.Printf("WARN Windows update finalization did not complete after readiness")
			return
		case <-ticker.C:
		}
	}
}

func supportsUpdateSupervisor() bool {
	manager := "unknown"
	switch svcmgr.DetectServiceManager() {
	case svcmgr.ServiceSystemd:
		manager = "systemd"
	case svcmgr.ServiceRunit:
		manager = "runit"
	case svcmgr.ServiceLaunchd:
		manager = "launchd"
	case svcmgr.ServiceBSDRC:
		manager = "rc.d"
	case svcmgr.ServiceWindows:
		manager = "windows"
	default:
		if runtime.GOOS == "linux" {
			for _, path := range []string{"/run/service", "/run/s6/services", "/etc/s6-overlay/s6-rc.d"} {
				if info, err := os.Stat(path); err == nil && info.IsDir() {
					manager = "s6"
					break
				}
			}
		}
	}
	return updatepkg.SupportsSupervisorRestart(manager)
}

func firstNotice(dataDir, version string) bool {
	notice, err := (updatepkg.Installer{DataDir: dataDir}).FirstNotice(version)
	if err != nil {
		logSchedulerf("WARN update notification marker could not be stored: %v", err)
		return true
	}
	return notice
}

func nextDailyRunAt(after time.Time, hour, minute int) time.Time {
	next := time.Date(after.Year(), after.Month(), after.Day(), hour, minute, 0, 0, after.Location())
	if !next.After(after) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func nextDailyRunIn(after time.Time, hour, minute int, zone string) time.Time {
	location, err := time.LoadLocation(zone)
	if err != nil {
		location = after.Location()
	}
	return nextDailyRunAt(after.In(location), hour, minute)
}

func refreshGeoIP(dataDir string) error {
	return refreshGeoIPContext(context.Background(), dataDir)
}

func refreshGeoIPContext(ctx context.Context, dataDir string) error {
	geoipDir := filepath.Join(dataDir, "security", "geoip")
	return refreshGeoIPInDirContext(ctx, geoipDir)
}

func refreshGeoIPInDirContext(ctx context.Context, geoipDir string) error {
	_, downloadErr := geoip.DownloadSelectedDatabasesContext(ctx, geoipDir, true, true, true)
	if ctx.Err() != nil {
		return errors.Join(downloadErr, ctx.Err())
	}
	paths := geoip.GetDatabasePathsInDir(geoipDir)
	initializeErr := geoip.Initialize(paths.CityIPv4DB, paths.CityIPv6DB, paths.CountryDB, paths.ASNDB)
	return errors.Join(downloadErr, initializeErr)
}

func nextGeoIPRun(now time.Time, configured string, interval time.Duration) time.Time {
	if configured != "weekly" {
		return now.Add(interval)
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
	daysUntilSunday := (int(time.Sunday) - int(now.Weekday()) + 7) % 7
	next = next.AddDate(0, 0, daysUntilSunday)
	if !now.Before(next) {
		next = next.AddDate(0, 0, 7)
	}
	return next
}

func parseConfigDuration(value string, fallback time.Duration) time.Duration {
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return fallback
	}
	return duration
}

func RedactNotificationError(message string, cfg *config.ServerConfig) string {
	return redactNotificationError(message, cfg)
}
func ResolvedSSLDomains(certificateDomains []string) []string {
	return resolvedSSLDomains(certificateDomains)
}
func ToSSLManagerConfig(cfg *config.ServerConfig, configDir string, db *database.DB) sslmanager.Config {
	return toSSLManagerConfig(cfg, configDir, db)
}

func RegisterSecurityCleanupTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string) {
	registerSecurityCleanupTask(s, db, cfg, securityDir)
}

func RegisterCookieKeyRotationTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig) {
	registerCookieKeyRotationTask(s, db, cfg)
}

func RegisterPGPKeyserverRetryTask(s *scheduler.Scheduler, db *database.DB, cfg *config.ServerConfig, securityDir string) {
	registerPGPKeyserverRetryTask(s, db, cfg, securityDir)
}

func CleanupRetiredPGPKey(securityDir string, now time.Time) error {
	return cleanupRetiredPGPKey(securityDir, now)
}

func RegisterSSLRenewalTask(s *scheduler.Scheduler, manager *sslmanager.Manager, domains []string, cfg *config.ServerConfig, db *database.DB, notificationManagers ...*notification.Manager) {
	registerSSLRenewalTask(s, manager, domains, cfg, db, notificationManagers...)
}
func TorConfigFromConfig(cfg config.TorConfig) overlay.TorConfig { return torConfigFromConfig(cfg) }
func InitializeGeoIP(dataDir string) error                       { return initializeGeoIP(dataDir) }
func InitializeGeoIPInDir(geoipDir string) error                 { return initializeGeoIPInDir(geoipDir) }
func InitializeGeoIPAt(geoipDir string, databasesExist func(string, bool, bool, bool) bool, download func(string, bool, bool, bool) (*geoip.DatabaseFiles, error), getPaths func(string) *geoip.DatabaseFiles, initialize func(string, string, string, string) error) error {
	return initializeGeoIPAt(geoipDir, databasesExist, download, getPaths, initialize)
}

func RegisterUpdateTask(s *scheduler.Scheduler, cfg *config.ServerConfig, dataDir string, elevated bool, db *database.DB, restart chan<- struct{}) {
	installer, err := (updatepkg.Installer{DataDir: dataDir}).ResolvePaths()
	if err != nil {
		logSchedulerf("WARN update paths could not be resolved: %v", err)
		installer = updatepkg.Installer{DataDir: dataDir}
	}
	registerUpdateTask(s, cfg, dataDir, elevated, db, restart, installer)
}
func RegisterUpdateTaskWithInstaller(s *scheduler.Scheduler, cfg *config.ServerConfig, dataDir string, elevated bool, db *database.DB, restart chan<- struct{}, installer updatepkg.Installer) {
	registerUpdateTask(s, cfg, dataDir, elevated, db, restart, installer)
}
func SupportsUpdateSupervisor() bool           { return supportsUpdateSupervisor() }
func FirstNotice(dataDir, version string) bool { return firstNotice(dataDir, version) }
func NextDailyRun(after time.Time, location *time.Location) time.Time {
	return nextDailyRun(after, location)
}

func NextDailyRunAt(after time.Time, hour, minute int) time.Time {
	return nextDailyRunAt(after, hour, minute)
}

func NextDailyRunIn(after time.Time, hour, minute int, zone string) time.Time {
	return nextDailyRunIn(after, hour, minute, zone)
}
func RefreshGeoIP(dataDir string) error { return refreshGeoIP(dataDir) }
func RefreshGeoIPContext(ctx context.Context, dataDir string) error {
	return refreshGeoIPContext(ctx, dataDir)
}
func NextGeoIPRun(now time.Time, configured string, interval time.Duration) time.Time {
	return nextGeoIPRun(now, configured, interval)
}

func ParseConfigDuration(value string, fallback time.Duration) time.Duration {
	return parseConfigDuration(value, fallback)
}
