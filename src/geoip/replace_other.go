//go:build !windows

package geoip

import "os"

func replaceFile(source, destination string) error {
	return os.Rename(source, destination)
}
