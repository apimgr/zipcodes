package main

import (
	"strconv"
	"time"
)

var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildEpoch   = "0"
	BuildDate    = "N/A"
	OfficialSite = ""
)

func init() {
	BuildDate = buildDate()
}

func buildEpoch() int64 {
	epoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

func buildDate() string {
	if epoch := buildEpoch(); epoch > 0 {
		return time.Unix(epoch, 0).UTC().Format(time.RFC3339)
	}
	return "N/A"
}
