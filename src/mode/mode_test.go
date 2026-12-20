package mode

import (
	"errors"
	"testing"
)

func TestModesAndPresentation(t *testing.T) {
	if err := Initialize("dev"); err != nil {
		t.Fatal(err)
	}
	if !IsDevelopment() || !IsAppModeDev() || IsProduction() || ShouldShowDebugEndpoints() || ShouldCacheTemplates() || ShouldCacheStaticFiles() || !ShouldEnableAutoReload() || ShouldEnableProfiling() {
		t.Fatal("development mode flags are inconsistent")
	}
	if got := GetCacheHeaders(); got["Cache-Control"] != "no-cache, no-store, must-revalidate" {
		t.Fatalf("development cache headers = %#v", got)
	}
	if detail := GetErrorDetail(errors.New("detail")); detail != "An internal error occurred. Please try again later." {
		t.Fatalf("development HTTP error detail = %q", detail)
	}
	if detail := GetPanicRecoveryDetail("panic"); detail != "Internal Server Error" {
		t.Fatalf("panic HTTP detail = %q", detail)
	}
	if Development.String() != "development" {
		t.Fatal("mode string mismatch")
	}
	if err := Initialize("prod"); err != nil {
		t.Fatal(err)
	}
	if !IsProduction() || GetLogLevel() != "info" || GetErrorDetail(errors.New("secret")) != "An internal error occurred. Please try again later." || GetPanicRecoveryDetail("secret") != "Internal Server Error" {
		t.Fatal("production mode behavior mismatch")
	}
	if got := GetCacheHeaders(); got["Cache-Control"] != "public, max-age=31536000, immutable" {
		t.Fatalf("production cache headers = %#v", got)
	}
	if _, err := ParseMode("invalid"); err == nil {
		t.Fatal("ParseMode accepted an invalid value")
	}
	if err := Initialize("invalid"); err == nil {
		t.Fatal("Initialize accepted an invalid mode")
	}
}

func TestModeEnvironmentInitialization(t *testing.T) {
	t.Setenv("MODE", "development")
	if err := Initialize(""); err != nil {
		t.Fatal(err)
	}
	if !IsDevelopment() {
		t.Fatal("environment mode was ignored")
	}
	t.Setenv("MODE", "production")
	if err := Initialize("dev"); err != nil {
		t.Fatal(err)
	}
	if !IsDevelopment() {
		t.Fatal("CLI mode did not take priority")
	}
}

func TestDebugModeAndFlagPrecedence(t *testing.T) {
	t.Setenv("MODE", "")
	t.Setenv("DEBUG", "")
	if err := Initialize("", "debug"); err != nil {
		t.Fatal(err)
	}
	if !IsDebugMode() || !IsAppModeDev() || !IsDebugEnabled() || !ShouldShowDebugEndpoints() || !ShouldEnableProfiling() {
		t.Fatal("debug mode did not enable its default debug flag")
	}
	if GetLogLevel() != "debug" || !ShouldEnableAutoReload() || GetCacheHeaders()["Cache-Control"] != "no-cache, no-store, must-revalidate" {
		t.Fatal("debug mode did not inherit development diagnostics")
	}
	t.Setenv("DEBUG", "false")
	if err := Initialize("", "debug"); err != nil {
		t.Fatal(err)
	}
	if !IsDebugMode() || IsDebugEnabled() {
		t.Fatal("explicit DEBUG=false did not override debug mode default")
	}
	SetDebugEnabled(true)
	if !ShouldShowDebugEndpoints() || !ShouldEnableProfiling() {
		t.Fatal("explicit debug flag did not enable diagnostics")
	}
}

func TestModeConfigFallbackAndCLIOverride(t *testing.T) {
	t.Setenv("MODE", "")
	t.Setenv("DEBUG", "false")
	if err := Initialize("", "development"); err != nil || !IsDevelopment() {
		t.Fatalf("config mode fallback = %s, %v", Get(), err)
	}
	if err := Initialize("production", "debug"); err != nil || !IsProduction() {
		t.Fatalf("CLI mode precedence = %s, %v", Get(), err)
	}
	SetDebugEnabled(true)
	if GetLogLevel() != "debug" || GetErrorDetail(errors.New("detail")) != "An internal error occurred. Please try again later." {
		t.Fatal("debug flag did not enable diagnostics in production mode")
	}
	SetDebugEnabled(false)
}
