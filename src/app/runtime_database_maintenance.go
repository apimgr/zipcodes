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
	mu          sync.Mutex
	active      bool
	since       time.Time
	attempts    int
	maxAttempts int
	interval    time.Duration
	lastAttempt *time.Time
	nextAttempt *time.Time
	ctx         context.Context
	db          *database.DB
	cfg         *config.ServerConfig
	server      *server.Server
	notify      func(string, map[string]string)
}

func startRuntimeDatabaseRecovery(ctx context.Context, cfg *config.ServerConfig, db *database.DB, srv *server.Server, notify func(string, map[string]string)) {
	recovery := &runtimeDatabaseRecovery{
		ctx: ctx, cfg: cfg, db: db, server: srv, notify: notify,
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
	if err := logging.Audit(logging.AuditEvent{Event: "server.maintenance_entered", Category: "server", Severity: "error", ActorType: "system", Details: map[string]any{"reason": "database_connection", "source": "runtime_write"}, Source: "system", Success: false}); err != nil {
		log.Printf("WARN could not record runtime maintenance entry audit event: %v", err)
	}
	if recovery.notify != nil && recovery.cfg.Server.Maintenance.Notify.OnEnter && recovery.cfg.Server.Notifications.DatabaseError.Enabled {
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
		err := recovery.db.ProbeWrite(probeCtx)
		cancel()
		if err == nil {
			recovery.recovered()
			return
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

func (recovery *runtimeDatabaseRecovery) recovered() {
	recovery.mu.Lock()
	since := recovery.since
	attempts := recovery.attempts
	recovery.active = false
	recovery.publishLocked()
	recovery.mu.Unlock()

	duration := time.Since(since)
	log.Printf("INFO database write probe succeeded; exiting runtime maintenance mode after %s", duration.Round(time.Second))
	if err := logging.Audit(logging.AuditEvent{Event: "server.maintenance_exited", Category: "server", ActorType: "system", Details: map[string]any{"reason": "database_connection", "duration_seconds": int64(duration.Seconds()), "attempts": attempts}, Source: "system", Success: true}); err != nil {
		log.Printf("WARN could not record runtime maintenance recovery audit event: %v", err)
	}
	if recovery.notify != nil && recovery.cfg.Server.Maintenance.Notify.OnExit {
		recovery.notify("maintenance_recovered", map[string]string{"reason": "database_connection", "duration": duration.Round(time.Second).String(), "duration_seconds": fmt.Sprint(int64(duration.Seconds()))})
	}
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
