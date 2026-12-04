package update

import (
	"fmt"
	"os"
	"strings"
)

func RestartSelfAfterManualUpdate() error {
	return restartSelfWithArgs(stripManualUpdateCommand(os.Args[1:]))
}

func RestartSelfAfterManualUpdateAttempt(version string) error {
	if !validUpdateVersion(version) {
		return fmt.Errorf("invalid update attempt version %q", version)
	}
	return restartSelfWithEnvironment(stripManualUpdateCommand(os.Args[1:]), restartEnvironment(version, false))
}

func RestartSelfAfterManualUpdateWithoutAttempt() error {
	return restartSelfWithEnvironment(stripManualUpdateCommand(os.Args[1:]), restartEnvironment("", true))
}

func stripManualUpdateCommand(args []string) []string {
	result := make([]string, 0, len(args))
	for index := 0; index < len(args); {
		argument := args[index]
		if argument == "--update" || strings.HasPrefix(argument, "--update=") {
			index++
			if argument == "--update" && index < len(args) && !strings.HasPrefix(args[index], "-") {
				index++
			}
			continue
		}
		if argument == "--maintenance" && index+1 < len(args) && args[index+1] == "update" {
			index += 2
			if index < len(args) && !strings.HasPrefix(args[index], "-") {
				index++
			}
			continue
		}
		if strings.HasPrefix(argument, "--maintenance=") && strings.TrimPrefix(argument, "--maintenance=") == "update" {
			index++
			if index < len(args) && !strings.HasPrefix(args[index], "-") {
				index++
			}
			continue
		}
		result = append(result, argument)
		index++
	}
	return result
}
