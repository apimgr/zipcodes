package main

import (
	"context"
	"os"

	"github.com/apimgr/zipcodes/src/app"
	"github.com/apimgr/zipcodes/src/config"
)

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		os.Exit(mainConfigurationError(cfg.Runtime.Lang, err))
	}
	cfg.Runtime.Version = Version
	cfg.Runtime.CommitID = CommitID
	cfg.Runtime.BuildEpoch = BuildEpoch
	cfg.Runtime.BuildDate = BuildDate
	cfg.Runtime.OfficialSite = OfficialSite
	if err := app.Run(context.Background(), cfg); err != nil {
		os.Exit(mainApplicationError(cfg.Runtime.Lang, err))
	}
}
