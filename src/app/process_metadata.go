package app

import (
	"fmt"
	"strconv"
	"time"
)

var (
	RuntimeCommitID     = "N/A"
	RuntimeBuildDate    = "N/A"
	RuntimeOfficialSite string
)

type CommandError struct{ Code int }

func (failure CommandError) Error() string {
	return fmt.Sprintf("command exited with status %d", failure.Code)
}

func SetProcessBuildMetadata(version, commitID, buildEpoch, buildDate, officialSite string) {
	SetBuildMetadata(version, buildEpoch)
	if commitID != "" {
		RuntimeCommitID = commitID
	}
	if buildDate != "" {
		RuntimeBuildDate = buildDate
	}
	RuntimeOfficialSite = officialSite
}

func processBuildTime() string {
	if RuntimeBuildDate != "" && RuntimeBuildDate != "N/A" {
		return RuntimeBuildDate
	}
	epoch, err := strconv.ParseInt(RuntimeBuildEpoch, 10, 64)
	if err != nil || epoch <= 0 {
		return "N/A"
	}
	return time.Unix(epoch, 0).UTC().Format(time.RFC3339)
}
