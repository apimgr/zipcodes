package app

import "github.com/apimgr/zipcodes/src/paths"

func secureStartupPaths(configDir, dataDir string) error {
	return paths.SecureStartupPaths(configDir, dataDir, paths.IsSystemMode(), "zipcodes")
}
