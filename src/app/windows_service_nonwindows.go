//go:build !windows

package app

import (
	"context"

	"github.com/apimgr/zipcodes/src/config"
)

func runAsWindowsService(context.Context, config.ServerConfig) (bool, error) {
	return false, nil
}
