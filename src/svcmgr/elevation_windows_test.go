//go:build windows

package svcmgr

import "testing"

func TestWindowsCommandLineQuotesArguments(t *testing.T) {
	got := windowsCommandLine([]string{`C:\Program Files\Zipcodes\zipcodes.exe`, `--config`, `C:\Users\A B\config dir`, `a"b`, `trailing\\`})
	want := `"C:\Program Files\Zipcodes\zipcodes.exe" --config "C:\Users\A B\config dir" "a\"b" trailing\\`
	if got != want {
		t.Fatalf("windowsCommandLine() = %q, want %q", got, want)
	}
}
