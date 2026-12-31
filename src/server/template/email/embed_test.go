package emailtemplates

import (
	"io/fs"
	"testing"
)

func TestEmbeddedDefaultTemplatesAreComplete(t *testing.T) {
	required := []string{
		"security_alert", "backup_complete", "backup_failed", "ssl_expiring", "ssl_renewed",
		"ssl_renewal_failed", "scheduler_error", "startup", "shutdown", "disk_low", "database_error",
		"update_available", "update_installed", "update_failed", "update_staged", "test",
		"contact", "security_report", "security_report_ack", "security_ack_encrypted", "security_report_status", "security_status_encrypted",
		"maintenance_entered", "maintenance_recovered", "maintenance_exhausted", "self_healing_exhausted", "database_recovered",
	}
	for _, name := range required {
		data, err := fs.ReadFile(FS(), name+".tmpl")
		if err != nil {
			t.Errorf("embedded template %q is missing: %v", name, err)
			continue
		}
		if len(data) == 0 {
			t.Errorf("embedded template %q is empty", name)
		}
	}
	entries, err := fs.Glob(FS(), "*.tmpl")
	if err != nil {
		t.Fatalf("list embedded templates: %v", err)
	}
	if len(entries) != len(required) {
		t.Fatalf("embedded template count = %d, want %d required defaults", len(entries), len(required))
	}
}
