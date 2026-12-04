package app

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestOptionalRemoteDatabaseCacheFailureWarnsOnce(t *testing.T) {
	var output bytes.Buffer
	var warningOnce sync.Once
	warn := func(err error) {
		_, _ = output.WriteString("WARN optional remote SQLite cache disabled for this run: " + err.Error() + "\n")
	}
	err := errors.New("cache is unavailable")
	warnOptionalFeatureOnce(&warningOnce, err, warn)
	warnOptionalFeatureOnce(&warningOnce, err, warn)

	if got := strings.Count(output.String(), "optional remote SQLite cache disabled for this run"); got != 1 {
		t.Fatalf("optional cache warning count = %d, output %q", got, output.String())
	}
}
