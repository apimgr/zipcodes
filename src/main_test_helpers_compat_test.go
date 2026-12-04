package main

import (
	"strconv"

	"github.com/apimgr/zipcodes/src/app"
	"github.com/apimgr/zipcodes/src/config"
)

type booleanFlag struct{ value bool }

func (value *booleanFlag) String() string { return strconv.FormatBool(value.value) }

func (value *booleanFlag) Set(input string) error {
	parsed, err := config.ParseBool(input, value.value)
	if err == nil {
		value.value = parsed
	}
	return err
}

func (*booleanFlag) IsBoolFlag() bool { return true }

func checkServerStatus(port ...string) int { return app.CheckServerStatus(port...) }

func formatI2PStatus(state, status, provider string) string {
	return app.FormatI2PStatus(state, status, provider)
}

func titleStatus(status string) string { return app.TitleStatus(status) }

func printHelp() { app.PrintHelp() }

func handleServiceCommand(command string) error { return app.HandleServiceCommand(command) }

func handleMaintenanceMode(mode string) { app.HandleMaintenanceMode(mode) }

func resolveI2PEnabled(configured, flagProvided, flagEnabled bool, envValue string, envSet bool) (bool, error) {
	return app.ResolveI2PEnabled(configured, flagProvided, flagEnabled, envValue, envSet)
}

func normalizeServerBooleanArgs(args []string) []string {
	return app.NormalizeServerBooleanArgs(args)
}
