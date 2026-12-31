package specversion

import (
	"os"
	"regexp"
	"testing"
	"time"
)

func TestCurrentMatchesAISpecificationTitle(t *testing.T) {
	data, err := os.ReadFile("../../../AI.md")
	if err != nil {
		t.Fatal(err)
	}
	title := regexp.MustCompile(`(?m)^# .* - [0-9]+\.[0-9]+\.(\d{12})$`).FindSubmatch(data)
	if len(title) != 2 {
		t.Fatal("AI.md title does not contain a twelve-digit specification version")
	}
	if got := string(title[1]); Current != got {
		t.Fatalf("Current = %q but AI.md title version is %q", Current, got)
	}
}

func TestAppResetConstantsMatchSpec(t *testing.T) {
	data, err := os.ReadFile("../../../SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	section := regexp.MustCompile(`(?ms)^## App reset\s*\n(.*?)(?:^## |\z)`).FindSubmatch(data)
	if len(section) != 2 {
		t.Fatal("SPEC.md has no App reset section")
	}
	reset := regexp.MustCompile(`(?m)^app_reset:\s*(\S+)\s*$`).FindSubmatch(section[1])
	if len(reset) != 2 {
		t.Fatal("SPEC.md App reset section has no app_reset setting")
	}
	if got := string(reset[1]); (got == "true") != AppReset {
		t.Fatalf("AppReset = %t but SPEC.md app_reset is %q", AppReset, got)
	}
	cutoff := regexp.MustCompile(`(?m)^reset_cutoff:\s*(\d{12})\s*$`).FindSubmatch(section[1])
	if len(cutoff) == 2 && string(cutoff[1]) != AppResetCutoff {
		t.Fatalf("AppResetCutoff = %q but SPEC.md reset_cutoff is %q", AppResetCutoff, cutoff[1])
	}
	floor := regexp.MustCompile(`(?m)^reset_floor:\s*(\d{12})\s*$`).FindSubmatch(section[1])
	if len(floor) == 2 && string(floor[1]) != AppResetFloor {
		t.Fatalf("AppResetFloor = %q but SPEC.md reset_floor is %q", AppResetFloor, floor[1])
	}
	if len(floor) == 0 && AppResetFloor != "" {
		t.Fatalf("AppResetFloor = %q but SPEC.md has no reset_floor", AppResetFloor)
	}
}

func TestResetThresholdAndRecordedVersionHonorFloorAndReachedCutoff(t *testing.T) {
	now := time.Date(2026, time.December, 31, 15, 20, 0, 0, time.UTC)
	if got := resetThreshold("202612311520", "202612311211", "202612300000", true, now); got != "202612311520" {
		t.Fatalf("enabled reset threshold = %q", got)
	}
	if got := resetThreshold("202612311520", "202612311211", "202612311530", false, now); got != "202612311530" {
		t.Fatalf("future floor threshold = %q", got)
	}
	if got := recordedVersion("202612311520", "202612311530", "202612311540", true, now); got != "202612311540" {
		t.Fatalf("recorded version with future values = %q", got)
	}
}
