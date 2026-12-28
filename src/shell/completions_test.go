package shell

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	clientcommand "github.com/apimgr/zipcodes/src/client/command"
	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestHandleShellCompletionsAndInit(t *testing.T) {
	for _, shellName := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		t.Run(shellName, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if handled, code := Handle([]string{"--shell", "completions", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 0 || stdout.Len() == 0 || stderr.Len() != 0 {
				t.Fatalf("completion result: handled=%t code=%d stdout=%q stderr=%q", handled, code, stdout.String(), stderr.String())
			}
			if strings.Contains(stdout.String(), "--format") || strings.Contains(stdout.String(), "--output") || strings.Contains(stdout.String(), "--theme") {
				t.Fatalf("completion script hardcodes flag definitions instead of asking the binary: %q", stdout.String())
			}
			for _, marker := range []string{"__complete", "--shell"} {
				if !strings.Contains(stdout.String(), marker) {
					t.Errorf("%s completion script does not call the binary resolver: %q", shellName, stdout.String())
				}
			}
			stdout.Reset()
			if handled, code := Handle([]string{"--shell", "init", shellName}, "zipcodes-cli", "en", &stdout, &stderr); !handled || code != 0 || stdout.Len() == 0 {
				t.Fatalf("init result: handled=%t code=%d stdout=%q", handled, code, stdout.String())
			}
		})
	}
}

func TestFullLineCompletionAcrossSupportedShells(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	profileDirectory := filepath.Join(configRoot, "apimgr", "zipcodes")
	if err := os.MkdirAll(profileDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDirectory, "dev.yml"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, shellName := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		t.Run(shellName, func(t *testing.T) {
			values := runCompletion(t, "zipcodes-cli", "zipcodes-cli search --format ", shellName)
			for _, want := range []string{"table", "json", "plain"} {
				if !containsValue(values, want) {
					t.Errorf("format values = %v, missing %q", values, want)
				}
			}

			beforeCommand := runCompletion(t, "zipcodes-cli", "zipcodes-cli --format json search --l", shellName)
			afterCommand := runCompletion(t, "zipcodes-cli", "zipcodes-cli search --format json --l", shellName)
			if !containsValue(beforeCommand, "--limit") || !containsValue(afterCommand, "--limit") {
				t.Errorf("global/search flags missing across command/flag order: before=%v after=%v", beforeCommand, afterCommand)
			}

			unused := runCompletion(t, "zipcodes-cli", "zipcodes-cli --format json ", shellName)
			if containsValue(unused, "--format") {
				t.Errorf("completion repeated an already-used flag: %v", unused)
			}
			lookup := runCompletion(t, "zipcodes-cli", "zipcodes-cli lookup 90210 ", shellName)
			if containsValue(lookup, "--limit") {
				t.Errorf("search-only limit was offered for lookup: %v", lookup)
			}

			profiles := runCompletion(t, "zipcodes-cli", "zipcodes-cli --config d", shellName)
			if !containsValue(profiles, "dev") {
				t.Errorf("dynamic profile names = %v, missing dev", profiles)
			}
			shells := runCompletion(t, "zipcodes-cli", "zipcodes-cli --shell completions ", shellName)
			for _, want := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
				if !containsValue(shells, want) {
					t.Errorf("dynamic shell names = %v, missing %q", shells, want)
				}
			}
			initShells := runCompletion(t, "zipcodes-cli", "zipcodes-cli --shell init ", shellName)
			for _, want := range []string{"bash", "zsh", "fish", "sh", "dash", "ksh", "powershell", "pwsh"} {
				if !containsValue(initShells, want) {
					t.Errorf("dynamic init shell names = %v, missing %q", initShells, want)
				}
			}
			initShellsEquals := runCompletion(t, "zipcodes-cli", "zipcodes-cli --shell=init ", shellName)
			for _, want := range []string{"sh", "dash", "ksh"} {
				if !containsValue(initShellsEquals, want) {
					t.Errorf("equals-form init shell names = %v, missing %q", initShellsEquals, want)
				}
			}
		})
	}
}

func TestClientCompletionCommandsMatchSharedCommandDefinitions(t *testing.T) {
	got := runCompletion(t, "zipcodes-cli", "zipcodes-cli ", "bash")
	commands := make([]string, 0, len(got))
	for _, value := range got {
		if !strings.HasPrefix(value, "-") {
			commands = append(commands, value)
		}
	}
	want := append(clientcommand.Names(), clientcommand.APICommand)
	if strings.Join(commands, ",") != strings.Join(want, ",") {
		t.Fatalf("completion commands = %v, want shared definitions %v", commands, want)
	}
}

func TestServerCompletionDefinitionsMatchHelpAndMaintenanceModes(t *testing.T) {
	helper := i18n.T("en", "cli.server_help", map[string]any{"command": "zipcodes", "version": "1.0.0", "docs": "https://example.test/docs"})
	spec := completionSpecFor("zipcodes")
	for _, flag := range []string{"help", "version", "status", "config", "logs", "log", "cache", "pid", "backup", "address", "port", "baseurl", "daemon", "debug", "color", "lang", "shell", "mode", "update", "maintenance", "service", "include-ssl", "include-data"} {
		if !strings.Contains(helper, "--"+flag) {
			t.Fatalf("server help does not define --%s", flag)
		}
		if _, found := findCompletionFlag(spec, flag); !found {
			t.Errorf("server completion schema omitted --%s from server help", flag)
		}
	}
	if strings.Contains(helper, "--i2p") {
		t.Fatal("server help exposes an I2P flag despite I2P being configuration-only")
	}
	if _, found := findCompletionFlag(spec, "i2p"); found {
		t.Fatal("server completion exposes an I2P flag despite I2P being configuration-only")
	}
	for _, test := range []struct {
		line string
		want []string
	}{
		{line: "zipcodes --shell ", want: []string{"completions", "init"}},
		{line: "zipcodes --shell init ", want: []string{"bash", "zsh", "fish", "sh", "dash", "ksh", "powershell", "pwsh"}},
		{line: "zipcodes --shell completions ", want: []string{"bash", "zsh", "fish", "powershell", "pwsh"}},
		{line: "zipcodes --color ", want: []string{"auto", "on", "off"}},
		{line: "zipcodes --mode ", want: []string{"production", "development", "debug"}},
		{line: "zipcodes --service ", want: []string{"start", "restart", "stop", "reload", "--install", "--uninstall", "--disable", "--help"}},
		{line: "zipcodes --maintenance ", want: []string{"on", "off", "mode", "backup", "restore", "pgp", "secret", "security", "tor", "setup", "token", "data", "compliance", "email", "scheduler", "update", "config"}},
		{line: "zipcodes --maintenance mode ", want: []string{"production", "development", "debug"}},
	} {
		if got := completionCandidates("zipcodes", test.line, len(test.line)); !sameValues(got, test.want) {
			t.Errorf("completion for %q = %v, want %v; service help=%q server spec=%+v", test.line, got, test.want, helpLine(helper, "--service"), spec)
		}
	}
}

func TestPowerShellCompletionPreservesTrailingCursorSpace(t *testing.T) {
	script, err := completionScript("powershell", "zipcodes-cli")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"$line = $commandAst.ToString()", "$wordToComplete.Length -eq 0", "$line += ' '", "$cursorPosition = $line.Length", "__complete $line $cursorPosition powershell"} {
		if !strings.Contains(script, required) {
			t.Errorf("PowerShell completion script omitted %q: %q", required, script)
		}
	}
}

func runCompletion(t *testing.T, binaryName, line, shellName string) []string {
	t.Helper()
	var stdout, stderr strings.Builder
	args := []string{"--shell", "__complete", line, strconv.Itoa(len(line)), shellName}
	if handled, code := Handle(args, binaryName, "en", &stdout, &stderr); !handled || code != 0 || stderr.Len() != 0 {
		t.Fatalf("completion for %q: handled=%t code=%d stdout=%q stderr=%q", line, handled, code, stdout.String(), stderr.String())
	}
	if stdout.Len() == 0 {
		return nil
	}
	return strings.Fields(stdout.String())
}

func containsValue(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func sameValues(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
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
