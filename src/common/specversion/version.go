package specversion

import "time"

const Current = "202612311544"

const AppReset = true

const AppResetCutoff = "202612311520"

const AppResetFloor = ""

func ResetEnabled() bool {
	return AppReset || AppResetFloor != ""
}

func ResetThreshold(now time.Time) string {
	return resetThreshold(Current, AppResetCutoff, AppResetFloor, AppReset, now)
}

func RecordedVersion(now time.Time) string {
	return recordedVersion(Current, AppResetCutoff, AppResetFloor, AppReset, now)
}

func resetThreshold(current, cutoff, floor string, appReset bool, now time.Time) string {
	threshold := floor
	if appReset {
		if current > threshold {
			threshold = current
		}
		if validVersion(cutoff) && cutoff <= now.UTC().Format("200601021504") && cutoff > threshold {
			threshold = cutoff
		}
	}
	return threshold
}

func recordedVersion(current, cutoff, floor string, appReset bool, now time.Time) string {
	version := current
	if appReset && validVersion(cutoff) && cutoff <= now.UTC().Format("200601021504") && cutoff > version {
		version = cutoff
	}
	if floor > version {
		version = floor
	}
	return version
}

func validVersion(value string) bool {
	if len(value) != 12 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
