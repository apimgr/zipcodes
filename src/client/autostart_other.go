//go:build !linux && !darwin && !windows

package main

import "errors"

func setStartAtLogin(bool) error {
	return errors.New("automatic login startup is not supported on this platform")
}

func startAtLoginEnabled() (bool, error) { return false, nil }
