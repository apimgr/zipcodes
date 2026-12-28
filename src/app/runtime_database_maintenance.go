package app

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/server"
)

type runtimeDatabaseRecovery struct {
	mu           sync.Mutex
	active       bool
	since        time.Time
	attempts     int
	maxAttempts  int
	interval     time.Duration
	lastAttempt  *time.Time
	nextAttempt  *time.Time
	ctx          context.Context
	dataDir      string
	marker       *maintenanceRecoveryMarker
	db           *database.DB
	cfg          *config.ServerConfig
	server       *server.Server
	notify       func(string, map[string]string)
	notifyReady  func() bool
	sendRecovery func(map[string]string)
}

func startRuntimeDatabaseRecovery(ctx context.Context, cfg *config.ServerConfig, db *database.DB, srv *server.Server, dataDir string, notify func(string, map[string]string), notifyReady func() bool, sendRecovery func(map[string]string)) {
	recovery := &runtimeDatabaseRecovery{
		ctx: ctx, cfg: cfg, db: db, server: srv, dataDir: dataDir, notify: notify, notifyReady: notifyReady, sendRecovery: sendRecovery,
		maxAttempts: cfg.Server.Maintenance.SelfHealing.MaxAttempts,
	}
	recovery.interval, _ = time.ParseDuration(cfg.Server.Maintenance.SelfHealing.RetryInterval)
	if recovery.interval <= 0 {
		recovery.interval = 30 * time.Second
	}
	db.SetRuntimeFailureNotifier(recovery.enter)
}

func (recovery *runtimeDatabaseRecovery) enter(cause error) {
	recovery.mu.Lock()
	if recovery.active || recovery.ctx.Err() != nil {
		recovery.mu.Unlock()
		return
	}
	recovery.active = true
	recovery.since = time.Now().UTC().Truncate(time.Second)
	recovery.attempts = 0
	recovery.nextAttempt = timePointer(recovery.since.Add(recovery.interval))
	recovery.publishLocked()
	since := recovery.since
	recovery.mu.Unlock()

	log.Printf("ERROR database write failed; entering runtime maintenance mode: %s", RedactNotificationError(cause.Error(), recovery.cfg))
	stateErr := recovery.ensureState()
	if stateErr == nil && recovery.notify != nil && recovery.cfg.Server.Maintenance.Notify.OnEnter && recovery.cfg.Server.Notifications.DatabaseError.Enabled {
		recovery.notify("database_error", map[string]string{"since": since.Format(time.RFC3339), "error": RedactNotificationError(cause.Error(), recovery.cfg)})
	}
	go recovery.run()
}

func (recovery *runtimeDatabaseRecovery) run() {
	for {
		timer := time.NewTimer(recovery.interval)
		select {
		case <-recovery.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		recovery.mu.Lock()
		if !recovery.active || recovery.maxAttempts > 0 && recovery.attempts >= recovery.maxAttempts {
			recovery.mu.Unlock()
			return
		}
		recovery.attempts++
		recovery.lastAttempt = timePointer(time.Now().UTC().Truncate(time.Second))
		recovery.nextAttempt = timePointer(recovery.lastAttempt.Add(recovery.interval))
		recovery.publishLocked()
		recovery.mu.Unlock()

		probeCtx, cancel := context.WithTimeout(recovery.ctx, 15*time.Second)
		err := recovery.ensureState()
		if err == nil {
			err = recovery.db.ProbeWrite(probeCtx)
		}
		cancel()
		if err == nil {
			if recoveryErr := recovery.recovered(); recoveryErr == nil {
				return
			} else {
				err = recoveryErr
				log.Printf("WARN runtime database recovery remains in maintenance: %v", recoveryErr)
			}
		} else {
			log.Printf("WARN runtime database self-healing attempt failed: %s", RedactNotificationError(err.Error(), recovery.cfg))
		}

		recovery.mu.Lock()
		exhausted := recovery.maxAttempts > 0 && recovery.attempts >= recovery.maxAttempts
		if exhausted {
			recovery.nextAttempt = nil
		}
		recovery.publishLocked()
		attempts := recovery.attempts
		recovery.mu.Unlock()
		log.Printf("WARN runtime database self-healing attempt %d failed: %s", attempts, RedactNotificationError(err.Error(), recovery.cfg))
		if exhausted {
			if auditErr := logging.Audit(logging.AuditEvent{Event: "server.self_healing_exhausted", Category: "server", Severity: "critical", ActorType: "system", Details: map[string]any{"reason": "database_connection", "attempts": attempts}, Source: "system", Success: false}); auditErr != nil {
				log.Printf("WARN could not record runtime self-healing exhaustion audit event: %v", auditErr)
			}
			if recovery.notify != nil {
				recovery.notify("maintenance_exhausted", map[string]string{"reason": "database_connection", "attempts": fmt.Sprint(attempts), "since": recovery.since.Format(time.RFC3339)})
			}
			return
		}
	}
}

func (recovery *runtimeDatabaseRecovery) ensureState() error {
	recovery.mu.Lock()
	marker := recovery.marker
	since := recovery.since
	recovery.mu.Unlock()
	if err := ensureMaintenanceRecoveryEpisode(recovery.dataDir, &marker, since); err != nil {
		log.Printf("ERROR runtime maintenance recovery state is unavailable: %v", err)
		return err
	}
	recovery.mu.Lock()
	recovery.marker = marker
	recovery.mu.Unlock()
	return nil
}

func (recovery *runtimeDatabaseRecovery) recovered() error {
	recovery.mu.Lock()
	since := recovery.since
	attempts := recovery.attempts
	marker := recovery.marker
	recovery.mu.Unlock()

	recoveredAt := time.Now().UTC()
	duration := recoveredAt.Sub(since)
	log.Printf("INFO database write probe succeeded; exiting runtime maintenance mode after %s", duration.Round(time.Second))
	var sendRecovery func(map[string]string)
	if recovery.sendRecovery != nil {
		sendRecovery = func(values map[string]string) {
			values["attempts"] = fmt.Sprint(attempts)
			recovery.sendRecovery(values)
		}
	}
	if err := completeMaintenanceRecovery(recovery.dataDir, marker, "self_healing", recoveredAt, recovery.notifyReady, sendRecovery); err != nil {
		return err
	}
	recovery.mu.Lock()
	recovery.active = false
	recovery.publishLocked()
	recovery.mu.Unlock()
	return nil
}

func (recovery *runtimeDatabaseRecovery) publishLocked() {
	recovery.server.SetRuntimeDatabaseMaintenance(server.RuntimeDatabaseMaintenance{
		Active: recovery.active, Since: recovery.since, Attempts: recovery.attempts,
		MaxAttempts: recovery.maxAttempts, LastAttempt: recovery.lastAttempt,
		NextAttempt: recovery.nextAttempt, Exhausted: recovery.maxAttempts > 0 && recovery.attempts >= recovery.maxAttempts && recovery.nextAttempt == nil && recovery.active,
	})
}

func timePointer(value time.Time) *time.Time {
	return &value
}
