package app

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/notifications"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

var updateNotificationState struct {
	sync.Mutex
	manager *notifications.Manager
	cfg     *config.ServerConfig
	dataDir string
	pending []updatepkg.Event
}

// BeginUpdateNotificationQueue captures update events emitted before SMTP and
// operator recipients have been initialized during startup.
func BeginUpdateNotificationQueue() {
	updateNotificationState.Lock()
	updateNotificationState.manager = nil
	updateNotificationState.cfg = nil
	updateNotificationState.pending = nil
	updateNotificationState.Unlock()
	updatepkg.SetContextEventHook(handleUpdateNotificationEventContext)
}

// ConfigureUpdateNotifications installs the runtime delivery target and drains
// startup events in their original order.
func ConfigureUpdateNotifications(manager *notifications.Manager, cfg *config.ServerConfig, dataDir string) {
	updateNotificationState.Lock()
	updateNotificationState.manager = manager
	updateNotificationState.cfg = cfg
	updateNotificationState.dataDir = dataDir
	pending := append([]updatepkg.Event(nil), updateNotificationState.pending...)
	updateNotificationState.pending = nil
	updateNotificationState.Unlock()
	for _, event := range pending {
		deliverUpdateNotification(event, manager, cfg)
		if event.Name == "update_installed" {
			acknowledgeUpdateInstalledEvent(dataDir)
		}
	}
}

func handleUpdateNotificationEventContext(ctx context.Context, event updatepkg.Event) {
	updateNotificationState.Lock()
	manager, cfg := updateNotificationState.manager, updateNotificationState.cfg
	dataDir := updateNotificationState.dataDir
	if manager == nil || cfg == nil {
		updateNotificationState.pending = append(updateNotificationState.pending, event)
		updateNotificationState.Unlock()
		return
	}
	updateNotificationState.Unlock()
	deliverUpdateNotificationContext(ctx, event, manager, cfg)
	if event.Name == "update_installed" {
		acknowledgeUpdateInstalledEvent(dataDir)
	}
}

func acknowledgeUpdateInstalledEvent(dataDir string) {
	if dataDir == "" {
		return
	}
	if err := (updatepkg.Installer{DataDir: dataDir}).AcknowledgeInstalledEvent(); err != nil && !os.IsNotExist(err) {
		log.Printf("WARN update.installed notification marker could not be acknowledged")
	}
}

func deliverUpdateNotification(event updatepkg.Event, manager *notifications.Manager, cfg *config.ServerConfig) {
	deliverUpdateNotificationContext(context.Background(), event, manager, cfg)
}

func deliverUpdateNotificationContext(ctx context.Context, event updatepkg.Event, manager *notifications.Manager, cfg *config.ServerConfig) {
	if cfg == nil {
		return
	}
	template, emailEnabled := updateNotificationTemplate(cfg.Server.Notifications.Email.Events, event.Name)
	if template == "" {
		return
	}
	version := strings.TrimSpace(event.Version)
	values := map[string]string{
		"version":          version,
		"current_version":  RuntimeVersion,
		"new_version":      version,
		"previous_version": event.PreviousVersion,
		"failure_stage":    event.FailureStage,
		"channel":          strings.TrimSpace(cfg.Server.Update.Branch),
		"reason":           updateNotificationReason(event.Reason, cfg),
	}
	if !emailEnabled {
		manager = nil
	}
	SendOperatorNotificationContext(ctx, manager, cfg, template, values, 5*time.Second)
}

func updateNotificationReason(message string, cfg *config.ServerConfig) string {
	message = redactNotificationError(message, cfg)
	if !containsFilesystemPath(message) {
		return message
	}
	language := "en"
	if cfg != nil {
		language = cfg.Server.I18N.DefaultLanguage
	}
	return i18n.T(language, "email_templates.update_failed.details_redacted", nil)
}

func containsFilesystemPath(message string) bool {
	if strings.ContainsAny(message, `/\`) {
		return true
	}
	return len(message) > 1 && ((message[0] >= 'A' && message[0] <= 'Z') || (message[0] >= 'a' && message[0] <= 'z')) && message[1] == ':'
}

func updateNotificationTemplate(events config.EmailEventsConfig, name string) (string, bool) {
	switch name {
	case "update_available":
		return name, events.UpdateAvailable
	case "update_installed":
		return name, events.UpdateInstalled
	case "update_failed":
		return name, events.UpdateFailed
	case "update_staged":
		return name, events.UpdateStaged
	default:
		return "", false
	}
}
