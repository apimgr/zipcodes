package main

import (
	"regexp"
	"strconv"
	"time"
)

// Build metadata is populated by the linker and shared by the server runtime.
var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildEpoch   = "0"
	OfficialSite = ""
	BuildDate    = "N/A"
)

func init() {
	if epoch := buildEpoch(); epoch > 0 {
		BuildDate = time.Unix(epoch, 0).UTC().Format(time.RFC3339)
	}
	if Version == "devel" || Version == "" {
		if regexp.MustCompile(`^[[:xdigit:]]{7,}$`).MatchString(CommitID) {
			Version = CommitID[:7]
		} else {
			Version = "devel"
		}
	}
}

func buildEpoch() int64 {
	epoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

func buildTime() string {
	if epoch := buildEpoch(); epoch > 0 {
		return time.Unix(epoch, 0).UTC().Format(time.RFC3339)
	}
	return "N/A"
}
