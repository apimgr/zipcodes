package shell

import (
	"strings"
	"testing"
)

func TestHandleShellCompletionsAndInit(t *testing.T) {
	for _, shellName := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		t.Run(shellName, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if handled, code := Handle([]string{"--shell", "completions", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 0 || stdout.Len() == 0 || stderr.Len() != 0 {
				t.Fatalf("completion result: handled=%t code=%d stdout=%q stderr=%q", handled, code, stdout.String(), stderr.String())
			}
			stdout.Reset()
			if handled, code := Handle([]string{"--shell", "init", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 0 || stdout.Len() == 0 {
				t.Fatalf("init result: handled=%t code=%d stdout=%q", handled, code, stdout.String())
			}
		})
	}
}

func TestHandlePlainShellCompletionErrorsAndSafeInit(t *testing.T) {
	for _, shellName := range []string{"sh", "dash", "ksh"} {
		t.Run(shellName, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if handled, code := Handle([]string{"--shell", "completions", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), shellName) {
				t.Fatalf("completion result: handled=%t code=%d stdout=%q stderr=%q", handled, code, stdout.String(), stderr.String())
			}
			stdout.Reset()
			stderr.Reset()
			if handled, code := Handle([]string{"--shell", "init", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 0 || !strings.HasPrefix(stdout.String(), "# zipcodes-cli: "+shellName+" has no programmable completion") || strings.Contains(stdout.String(), "--shell completions") || stderr.Len() != 0 {
				t.Fatalf("init result: handled=%t code=%d stdout=%q stderr=%q", handled, code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestHandleShellErrorsUseSelectedLanguageAndExitCodes(t *testing.T) {
	var stdout, stderr strings.Builder
	if handled, code := Handle([]string{"--shell", "completions", "sh"}, "zipcodes-cli", "es", &stdout, &stderr); !handled || code != 2 || !strings.Contains(stderr.String(), "no tiene autocompletado programable") {
		t.Fatalf("localized completion error: handled=%t code=%d stderr=%q", handled, code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if handled, code := Handle([]string{"--shell", "completions", "unsupported"}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 1 || !strings.Contains(stderr.String(), "Unsupported shell") {
		t.Fatalf("unsupported shell result: handled=%t code=%d stderr=%q", handled, code, stderr.String())
	}
}

func TestHandleShellUsageAndAutoDetection(t *testing.T) {
	var stdout, stderr strings.Builder
	if handled, code := Handle([]string{"--shell", "--help"}, "zipcodes", "en", &stdout, &stderr); !handled || code != 0 || !strings.Contains(stdout.String(), "--shell completions") {
		t.Fatalf("help result: handled=%t code=%d stdout=%q", handled, code, stdout.String())
	}
	stdout.Reset()
	if handled, code := Handle([]string{"--shell", "--help"}, "zipcodes", "es", &stdout, &stderr); !handled || code != 0 || !strings.Contains(stdout.String(), "Integración de shell para zipcodes:") {
		t.Fatalf("localized help result: handled=%t code=%d stdout=%q", handled, code, stdout.String())
	}
	stdout.Reset()
	if handled, code := Handle([]string{"--shell", "unsupported"}, "zipcodes", "en", &stdout, &stderr); !handled || code != 2 || stderr.Len() == 0 {
		t.Fatalf("invalid command result: handled=%t code=%d stderr=%q", handled, code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if handled, code := Handle([]string{"--shell"}, "zipcodes", "es", &stdout, &stderr); !handled || code != 2 || !strings.Contains(stderr.String(), "requiere completions") {
		t.Fatalf("localized usage result: handled=%t code=%d stderr=%q", handled, code, stderr.String())
	}
	t.Setenv("SHELL", "/bin/fish")
	stdout.Reset()
	stderr.Reset()
	if handled, code := Handle([]string{"--shell", "init"}, "zipcodes", "en", &stdout, &stderr); !handled || code != 0 || !strings.Contains(stdout.String(), "| source") {
		t.Fatalf("auto-detected init result: handled=%t code=%d stdout=%q", handled, code, stdout.String())
	}
}
