package app

import (
	"fmt"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func prepareStartupDatabase(configPath string, db *database.DB) error {
	if err := config.MigrateLegacyAppSecrets(configPath, db); err != nil {
		return err
	}
	if _, err := db.InitializeProjectSecrets(); err != nil {
		return err
	}
	return nil
}

func finishStartupDatabase(configPath string, db *database.DB, zipcodeData []byte, auditGenerated func(*database.DB) error) error {
	if err := prepareStartupDatabase(configPath, db); err != nil {
		return err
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
