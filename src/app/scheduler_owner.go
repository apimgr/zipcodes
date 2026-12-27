package app

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

func schedulerOwnerID(cli bool) string {
	if cli {
		return fmt.Sprintf("cli:%d", os.Getpid())
	}
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "unknown"
	}
	return fmt.Sprintf("node:%s:%d", host, os.Getpid())
}

func schedulerTaskLease(cfg *config.ServerConfig, name string) time.Duration {
	timeout := schedulerTaskTimeout(cfg, name)
	if timeout > time.Duration(1<<63-1)/2 {
		return time.Duration(1<<63 - 1)
	}
	lease := timeout * 2
	if lease < 10*time.Minute {
		return 10 * time.Minute
	}
	return lease
}

func schedulerTaskTimeout(cfg *config.ServerConfig, name string) time.Duration {
	if cfg != nil {
		if task, exists := cfg.Server.Scheduler.Tasks[name]; exists {
			if parsed, err := time.ParseDuration(strings.TrimSpace(task.Timeout)); err == nil && parsed > 0 {
				return parsed
			}
			interval := scheduledInterval(task.Schedule)
			timeout := interval / 2
			if timeout > time.Hour {
				return time.Hour
			}
			if timeout < 10*time.Second {
				return 10 * time.Second
			}
			return timeout
		}
	}
	return time.Hour
}
