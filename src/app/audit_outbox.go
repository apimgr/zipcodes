package app

import (
	"context"
	"log"
	"time"

	"github.com/apimgr/zipcodes/src/database"
)

func startAuditOutboxFlusher(ctx context.Context, db *database.DB) {
	if db == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		flush := func(flushContext context.Context) {
			if err := db.FlushAuditOutbox(flushContext); err != nil {
				log.Printf("WARN authoritative audit outbox flush will retry: %v", err)
			}
		}
		flush(ctx)
		for {
			select {
			case <-ctx.Done():
				flushContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				flush(flushContext)
				cancel()
				return
			case <-ticker.C:
				flush(ctx)
			}
		}
	}()
}
