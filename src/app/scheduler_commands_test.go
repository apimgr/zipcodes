package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"gopkg.in/yaml.v3"
)

func TestSetSchedulerTaskEnabledWritesSettingToServerConfigAndAudit(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "database"))
	cfg := config.DefaultConfig()
	if err := setSchedulerTaskEnabled(configDir, dataDir, cfg, "backup_daily", false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "server.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	schedulerConfig := values["scheduler"].(map[string]any)
	task := schedulerConfig["backup_daily"].(map[string]any)
	if task["enabled"] != false {
		t.Fatalf("written enabled value = %#v", task["enabled"])
	}
	if err := setSchedulerTaskEnabled(configDir, dataDir, cfg, "backup_daily", true); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "enabled: true") {
		t.Fatalf("enable change was not written: %s (%v)", data, err)
	}
	if err := setSchedulerTaskEnabled(configDir, dataDir, cfg, "missing", false, "es"); err == nil || err.Error() != "Tarea del planificador desconocida: missing." {
		t.Fatalf("Spanish unknown scheduler task error = %v", err)
	}
}

func TestSetSchedulerTaskEnabledRejectsMandatoryTasksWithoutChanges(t *testing.T) {
	for _, name := range []string{"cookie_key_rotation", "ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "ip_block_cleanup", "log_rotation", "healthcheck_self", "health_probe"} {
		t.Run(name, func(t *testing.T) {
			configDir, dataDir := t.TempDir(), t.TempDir()
			cfg := config.DefaultConfig()
			err := setSchedulerTaskEnabled(configDir, dataDir, cfg, name, false, "es")
			want := "La tarea del planificador no se puede deshabilitar: " + name + "."
			if err == nil || err.Error() != want {
				t.Fatalf("Spanish disable error = %v, want %q", err, want)
			}
			if _, statErr := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(statErr) {
				t.Fatalf("mandatory task disable changed server configuration: stat error = %v", statErr)
			}
		})
	}

	configDir, dataDir := t.TempDir(), t.TempDir()
	cfg := config.DefaultConfig()
	cfg.I2P.Enabled = true
	err := setSchedulerTaskEnabled(configDir, dataDir, cfg, "i2p_health", false, "es")
	if err == nil || !strings.Contains(err.Error(), "i2p_health") {
		t.Fatalf("enabled I2P health task disable error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(statErr) {
		t.Fatalf("enabled I2P health task disable changed server configuration: stat error = %v", statErr)
	}
}

func TestTorHealthTaskDisablingFollowsEffectiveTorAvailability(t *testing.T) {
	cfg := config.DefaultConfig()
	torPath := filepath.Join(t.TempDir(), "tor")
	if err := os.WriteFile(torPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.Tor.Binary = torPath
	if schedulerTaskCanBeDisabled("tor_health", cfg) {
		t.Fatal("tor_health can be disabled while Tor is enabled and available")
	}

	cfg.Tor.Enabled = false
	if !schedulerTaskCanBeDisabled("tor_health", cfg) {
		t.Fatal("tor_health cannot be disabled while Tor is disabled")
	}

	cfg.Tor.Enabled = true
	cfg.Tor.Binary = filepath.Join(t.TempDir(), "missing-tor")
	if !schedulerTaskCanBeDisabled("tor_health", cfg) {
		t.Fatal("tor_health cannot be disabled when Tor is unavailable")
	}
}

func TestSchedulerMaintenanceViewsRenderPersistedTaskState(t *testing.T) {
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("backup_daily", "0 3 * * *", now.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("backup_daily", "cli:123", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task acquired=%t err=%v", acquired, err)
	}
	if err := db.CompleteScheduledTaskRun("backup_daily", "cli:123", now, now.Add(2*time.Second), errors.New("temporary failure")); err != nil {
		t.Fatal(err)
	}
	cfg := &config.ServerConfig{}
	cfg.Server.Scheduler.Tasks = map[string]config.ScheduledTaskConfig{
		"backup_daily":  {Enabled: true, Schedule: "0 3 * * *"},
		"backup_weekly": {Enabled: false, Schedule: "0 3 * * 0"},
	}
	listOutput := captureStdout(t, func() {
		if err := printSchedulerTaskList(db, cfg); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(listOutput, "backup_daily") || !strings.Contains(listOutput, "failed") || !strings.Contains(listOutput, "disabled") {
		t.Fatalf("scheduler list omitted task state: %s", listOutput)
	}
	detailOutput := captureStdout(t, func() {
		if err := printSchedulerTaskDetails(db, cfg, "backup_daily", "es"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(detailOutput, "Error: temporary failure") || !strings.Contains(detailOutput, "Historial reciente:") || !strings.Contains(detailOutput, "fallida") {
		t.Fatalf("scheduler details omitted last error or history: %s", detailOutput)
	}
	historyOutput := captureStdout(t, func() {
		if err := printSchedulerTaskHistory(db, cfg, "backup_daily", "es"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(historyOutput, "Error: temporary failure") || !strings.Contains(historyOutput, "fallida") {
		t.Fatalf("scheduler history omitted recorded failure: %s", historyOutput)
	}
	if got := schedulerStatus("es", "interrupted"); got != "interrumpida" {
		t.Fatalf("Spanish interrupted status = %q", got)
	}
	if got := localizedSchedulerError("fr", "échec"); got != "Erreur : échec" {
		t.Fatalf("French scheduler error detail = %q", got)
	}
	if err := printSchedulerTaskDetails(db, cfg, "missing"); err == nil {
		t.Fatal("unknown scheduler task details unexpectedly succeeded")
	}
	if err := printSchedulerTaskDetails(nil, cfg, "missing", "es"); err == nil || err.Error() != "Tarea del planificador desconocida: missing." {
		t.Fatalf("Spanish unknown scheduler task error = %v", err)
	}
	if err := printSchedulerTaskHistory(nil, cfg, "missing", "es"); err == nil || err.Error() != "Tarea del planificador desconocida: missing." {
		t.Fatalf("Spanish unknown scheduler history error = %v", err)
	}
}

func TestSchedulerMaintenanceOutputUsesSelectedLanguage(t *testing.T) {
	help := captureStdout(t, func() { printSchedulerMaintenanceHelp("es") })
	if !strings.Contains(help, "Comandos de mantenimiento del planificador") || strings.Contains(help, `\\n`) {
		t.Fatalf("Spanish scheduler help = %q", help)
	}
	db, err := database.Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := &config.ServerConfig{}
	cfg.Server.Scheduler.Tasks = map[string]config.ScheduledTaskConfig{"backup_daily": {Enabled: false, Schedule: "0 3 * * *"}}
	output := captureStdout(t, func() {
		if err := printSchedulerTaskList(db, cfg, "es"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(output, "TAREA") || !strings.Contains(strings.ToLower(output), "desactivada") {
		t.Fatalf("Spanish scheduler list = %q", output)
	}
}

func TestSchedulerMaintenanceOperationalErrorsHideSystemDetails(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(configDir, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := HandleSchedulerMaintenanceWithRunner([]string{"list"}, configDir, t.TempDir(), nil, "es")
	if err == nil {
		t.Fatal("scheduler command unexpectedly succeeded")
	}
	want := "se produjo un error subyacente del sistema"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("localized scheduler error = %q, want %q", err, want)
	}
	if strings.Contains(err.Error(), configDir) || strings.Contains(strings.ToLower(err.Error()), "not a directory") {
		t.Fatalf("scheduler error exposed a path or system diagnostic: %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("localized scheduler error did not preserve the underlying cause")
	}
}

func TestSchedulerMaintenanceKeepsValidationErrorsSpecific(t *testing.T) {
	if !isElevatedAtStart() {
		t.Skip("scheduler maintenance authorization requires root in this test")
	}
	configDir, dataDir := t.TempDir(), t.TempDir()
	for _, test := range []struct {
		args []string
		want string
	}{
		{args: []string{"show", "missing"}, want: "Tarea del planificador desconocida: missing."},
		{args: []string{"disable", "security_cleanup"}, want: "La tarea del planificador no se puede deshabilitar: security_cleanup."},
	} {
		err := HandleSchedulerMaintenanceWithRunner(test.args, configDir, dataDir, nil, "es")
		if err == nil || err.Error() != test.want {
			t.Fatalf("scheduler validation error for %v = %v, want %q", test.args, err, test.want)
		}
	}
}

func TestSchedulerRunExecutesTheLocalTaskCallback(t *testing.T) {
	if !isElevatedAtStart() {
		t.Skip("scheduler maintenance authorization requires root in this test")
	}
	configDir, dataDir := t.TempDir(), t.TempDir()
	content := []byte("server:\n  scheduler:\n    tasks:\n      backup_daily:\n        enabled: true\n        schedule: '0 2 * * *'\n")
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	called := ""
	if err := HandleSchedulerMaintenanceWithRunner([]string{"run", "backup_daily"}, configDir, dataDir, func(name string) error {
		called = name
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if called != "backup_daily" {
		t.Fatalf("local task callback received %q", called)
	}
}
