package app

import (
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/notifications"
)

func TestStartupBannerUsesDetectedSMTPWithoutChangingConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.SMTP.Host = ""
	cfg.Server.Notifications.Email.SMTP.Port = 587
	status := notifications.Status{Configured: true, Enabled: true, Host: "127.0.0.1", Port: 25}

	host, port := startupBannerSMTP(cfg, status)
	if host != "127.0.0.1" || port != 25 {
		t.Fatalf("detected SMTP display = %s:%d, want 127.0.0.1:25", host, port)
	}
	if cfg.Server.Notifications.Email.SMTP.Host != "" || cfg.Server.Notifications.Email.SMTP.Port != 587 {
		t.Fatalf("displaying detected SMTP modified config: %+v", cfg.Server.Notifications.Email.SMTP)
	}
}

func TestStartupBannerSMTPPrefersConfiguredAddressAndOmitsUndetectedAddress(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.SMTP.Host = "smtp.configured.test"
	cfg.Server.Notifications.Email.SMTP.Port = 465
	status := notifications.Status{Configured: true, Enabled: true, Host: "127.0.0.1", Port: 25}
	if host, port := startupBannerSMTP(cfg, status); host != "smtp.configured.test" || port != 465 {
		t.Fatalf("configured SMTP display = %s:%d", host, port)
	}

	cfg.Server.Notifications.Email.SMTP.Host = ""
	status = notifications.Status{Reason: "SMTP unavailable"}
	if host, port := startupBannerSMTP(cfg, status); host != "" || port != 465 {
		t.Fatalf("undetected SMTP display = %s:%d, want no host and configured port", host, port)
	}
}
