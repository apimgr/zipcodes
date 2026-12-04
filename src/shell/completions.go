package shell

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

// Handle prints built-in shell completions or their shell initialization command.
func Handle(args []string, binaryName, language string, stdout, stderr io.Writer) (bool, int) {
	for index, arg := range args {
		if arg != "--shell" {
			continue
		}
		if index+1 >= len(args) {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.shell_requires_command", nil))
			return true, 2
		}
		command := args[index+1]
		if command == "--help" || command == "help" {
			printHelp(stdout, binaryName, language)
			return true, 0
		}
		if command != "completions" && command != "init" {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.shell_unsupported_command", map[string]any{"command": command}))
			return true, 2
		}
		shellName := detectShell()
		if index+2 < len(args) && !strings.HasPrefix(args[index+2], "-") {
			shellName = strings.ToLower(args[index+2])
		}
		if !supportedShell(shellName) {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.error_unsupported_shell", map[string]any{"shell": shellName}))
			return true, 1
		}
		if command == "completions" && !hasProgrammableCompletions(shellName) {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.error_no_completion_shell", map[string]any{"shell": shellName}))
			return true, 2
		}
		if command == "init" {
			if err := printInit(stdout, shellName, binaryName, language); err != nil {
				_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.shell_output_failed", map[string]any{"error": err}))
				return true, 2
			}
			return true, 0
		}
		if err := printCompletions(stdout, shellName, binaryName); err != nil {
			_, _ = fmt.Fprintln(stderr, i18n.T(language, "cli.shell_output_failed", map[string]any{"error": err}))
			return true, 2
		}
		return true, 0
	}
	return false, 0
}

func supportedShell(shellName string) bool {
	switch shellName {
	case "bash", "zsh", "fish", "sh", "dash", "ksh", "powershell", "pwsh":
		return true
	default:
		return false
	}
}

func hasProgrammableCompletions(shellName string) bool {
	switch shellName {
	case "bash", "zsh", "fish", "powershell", "pwsh":
		return true
	default:
		return false
	}
}

func detectShell() string {
	if value := strings.TrimSpace(os.Getenv("SHELL")); value != "" {
		return strings.ToLower(filepath.Base(value))
	}
	return "bash"
}

func printHelp(w io.Writer, binaryName, language string) {
	_, _ = fmt.Fprintln(w, i18n.T(language, "cli.shell_help", map[string]any{"binary": binaryName}))
}

func printCompletions(w io.Writer, shellName, binaryName string) error {
	commands := shellQuote(binaryName)
	words := "--help --version --server --token --token-file --config --output --theme --shell"
	var script string
	switch shellName {
	case "bash":
		script = fmt.Sprintf("complete -W '%s' -- %s\n", words, commands)
	case "zsh":
		functionName := "_" + shellIdentifier(filepath.Base(binaryName))
		script = fmt.Sprintf("#compdef %s\n%s() { _arguments '*:command:(%s)' }\ncompdef %s %s\n", commands, functionName, words, functionName, commands)
	case "fish":
		for _, word := range strings.Fields(words) {
			script += fmt.Sprintf("complete -c %s -f -l %s\n", commands, strings.TrimLeft(word, "-"))
		}
	case "powershell", "pwsh":
		script = fmt.Sprintf("Register-ArgumentCompleter -CommandName %s -ScriptBlock { param($wordToComplete) '%s'.Split(' ') | Where-Object { $_.StartsWith($wordToComplete) } }\n", commands, words)
	default:
		return fmt.Errorf("unsupported shell %q", shellName)
	}
	_, err := io.WriteString(w, script)
	return err
}

func shellIdentifier(value string) string {
	var out strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '_' {
			out.WriteRune(char)
		} else {
			out.WriteByte('_')
		}
	}
	if out.Len() == 0 || out.String()[0] >= '0' && out.String()[0] <= '9' {
		return "_" + out.String()
	}
	return out.String()
}

func printInit(w io.Writer, shellName, binaryName, language string) error {
	command := shellQuote(binaryName)
	var line string
	switch shellName {
	case "bash", "zsh":
		line = fmt.Sprintf("source <(%s --shell completions %s)\n", command, shellName)
	case "fish":
		line = fmt.Sprintf("%s --shell completions fish | source\n", command)
	case "sh", "dash", "ksh":
		line = "# " + i18n.T(language, "cli.shell_noop_comment", map[string]any{"binary": binaryName, "shell": shellName}) + "\n"
	case "powershell", "pwsh":
		line = fmt.Sprintf("Invoke-Expression (& %s --shell completions powershell)\n", command)
	default:
		return fmt.Errorf("unsupported shell %q", shellName)
	}
	_, err := io.WriteString(w, line)
	return err
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
