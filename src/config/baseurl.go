package config

import (
	"fmt"
	"strings"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
)

// NormalizeBaseURL validates and canonicalizes a server URL path prefix.
func NormalizeBaseURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return "/", nil
	}
	if !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "?#\\") {
		return "", fmt.Errorf("expected a safe absolute path prefix")
	}
	safe, err := projectpaths.SafePath(value)
	if err != nil {
		return "", fmt.Errorf("invalid path prefix: %w", err)
	}
	if safe == "" {
		return "/", nil
	}
	return "/" + safe, nil
}
