package app

import (
	"fmt"
	"log"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func prepareStartupDatabase(db *database.DB) error {
	recorded, reset, err := db.EnsureSpecVersion(config.SpecVersion)
	if err != nil {
		return err
	}
	if reset {
		if recorded == "" {
			recorded = "missing"
		}
		log.Printf("WARN database specification reset: recorded version %s is older than required version %s", recorded, config.SpecVersion)
	} else if recorded == "" || !validSpecVersionAtLeast(recorded, config.SpecVersion) {
		if recorded == "" {
			recorded = "missing"
		}
		log.Printf("WARN database template %s is older than required version %s; app_reset is not enabled", recorded, config.SpecVersion)
	}
	if _, err := db.InitializeProjectSecrets(); err != nil {
		return err
	}
	return nil
}

func validSpecVersionAtLeast(recorded, required string) bool {
	if len(recorded) != 12 || len(required) != 12 {
		return false
	}
	for index := range recorded {
		if recorded[index] < '0' || recorded[index] > '9' || required[index] < '0' || required[index] > '9' {
			return false
		}
	}
	return recorded >= required
}

func finishStartupDatabase(db *database.DB, zipcodeData []byte, auditGenerated func(*database.DB) error, configPath string, firstRun bool) error {
	if err := prepareStartupDatabase(db); err != nil {
		return err
	}
	if firstRun && configPath != "" {
		if err := config.RecordSpecVersion(configPath, config.SpecVersion); err != nil {
			return fmt.Errorf("record first-run configuration specification version: %w", err)
		}
	}
	if err := auditGenerated(db); err != nil {
		return err
	}
	if err := db.LoadFromJSON(zipcodeData); err != nil {
		return fmt.Errorf("load embedded zipcode dataset: %w", err)
	}
	return nil
}

func recordGeneratedSecretAudits(keys []string, recorded map[string]struct{}, record func(string) error) error {
	for _, key := range keys {
		if _, exists := recorded[key]; exists {
			continue
		}
		if err := record(key); err != nil {
			return fmt.Errorf("audit generated configuration secret %s: %w", key, err)
		}
		recorded[key] = struct{}{}
	}
	return nil
}

func persistPortBestEffort(port string, persist func(string) error, warn func(error)) {
	if err := persist(port); err != nil {
		warn(err)
	}
}
