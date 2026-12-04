package update

import (
	"os"
	"strings"
)

func restartEnvironment(attempt string, clearAttempt bool) []string {
	environment := os.Environ()
	result := make([]string, 0, len(environment)+1)
	found := false
	for _, entry := range environment {
		if strings.HasPrefix(entry, UpdateAttemptEnvironment+"=") {
			if clearAttempt {
				continue
			}
			if !found {
				result = append(result, UpdateAttemptEnvironment+"="+attempt)
				found = true
			}
			continue
		}
		result = append(result, entry)
	}
	if !clearAttempt && !found {
		result = append(result, UpdateAttemptEnvironment+"="+attempt)
	}
	return result
}
