package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	clientcommand "github.com/apimgr/zipcodes/src/client/command"
	"github.com/apimgr/zipcodes/src/common/i18n"
)

type completionFlag struct {
	name      string
	values    []string
	valueKind string
}

type completionSpec struct {
	commands        []string
	flags           []completionFlag
	commandArgs     map[string][]string
	maintenanceArgs map[string][]string
}

func completionCandidates(binaryName, line string, cursor int) []string {
	spec := completionSpecFor(binaryName)
	tokens, current := splitCompletionLine(line, cursor)
	if len(tokens) > 0 && filepath.Base(tokens[0]) == filepath.Base(binaryName) {
		tokens = tokens[1:]
	}
	if strings.HasPrefix(current, "--") && strings.Contains(current, "=") {
		flagName, prefix, _ := strings.Cut(current, "=")
		if definition, ok := findCompletionFlag(spec, flagName); ok {
			return filterCompletionValues(completionFlagValues(definition, tokens, prefix), prefix, flagName)
		}
	}
	if values, ok := shellSubcommandValues(tokens); ok {
		return filterCompletionValues(values, current, "")
	}
	if len(tokens) > 0 {
		if definition, ok := findCompletionFlag(spec, tokens[len(tokens)-1]); ok && (definition.valueKind != "" || len(definition.values) > 0) {
			return filterCompletionValues(completionFlagValues(definition, tokens[:len(tokens)-1], current), current, "")
		}
	}
	if values, ok := serverMaintenanceValues(spec, tokens); ok {
		return filterCompletionValues(values, current, "")
	}

	command := completionCommand(spec, tokens)
	used := make(map[string]struct{})
	for _, token := range tokens {
		if strings.HasPrefix(token, "--") {
			name, _, _ := strings.Cut(token, "=")
			used[name] = struct{}{}
		}
	}
	candidates := make([]string, 0, len(spec.commands)+len(spec.flags))
	if command == "" && !strings.HasPrefix(current, "-") {
		candidates = append(candidates, spec.commands...)
	}
	for _, definition := range spec.flags {
		if definition.name == "limit" && command != "" && command != "search" {
			continue
		}
		if _, alreadyUsed := used["--"+definition.name]; alreadyUsed {
			continue
		}
		candidates = append(candidates, "--"+definition.name)
	}
	if command != "" && len(spec.commandArgs[command]) > 0 && !strings.HasPrefix(current, "-") {
		candidates = append(candidates, spec.commandArgs[command]...)
	}
	return filterCompletionValues(candidates, current, "")
}

func completionSpecFor(binaryName string) completionSpec {
	if strings.HasSuffix(strings.ToLower(filepath.Base(binaryName)), "-cli") {
		commands := append(clientcommand.Names(), clientcommand.APICommand)
		clientFlags := clientcommand.FlagDefinitions()
		flags := make([]completionFlag, 0, len(clientFlags))
		for _, definition := range clientFlags {
			flags = append(flags, completionFlag{name: definition.Name, values: definition.Values, valueKind: definition.ValueKind})
		}
		return completionSpec{
			commands:    commands,
			flags:       flags,
			commandArgs: map[string][]string{"api": {"GET", "POST", "PUT", "PATCH", "DELETE"}},
		}
	}
	return serverCompletionSpec()
}

func completionFlagValues(definition completionFlag, tokens []string, prefix string) []string {
	switch definition.valueKind {
	case "shell":
		return []string{"completions", "init"}
	case "profiles":
		return append(clientConfigProfiles(), completionFiles(prefix)...)
	case "files":
		return completionFiles(prefix)
	case "maintenance":
		return definition.values
	case "service":
		return definition.values
	default:
		if len(definition.values) > 0 {
			return definition.values
		}
		return nil
	}
}

func shellSubcommandValues(tokens []string) ([]string, bool) {
	for index, token := range tokens {
		command := ""
		switch {
		case token == "--shell" && index+1 < len(tokens):
			command = tokens[index+1]
			index++
		case strings.HasPrefix(token, "--shell="):
			command = strings.TrimPrefix(token, "--shell=")
		default:
			continue
		}
		if index+1 < len(tokens) {
			return nil, false
		}
		switch command {
		case "init":
			return supportedShellNames(), true
		case "completions":
			return programmableShellNames(), true
		default:
			return nil, false
		}
	}
	return nil, false
}

func serverCompletionSpec() completionSpec {
	help := i18n.T("en", "cli.server_help", map[string]any{"command": "zipcodes", "version": "", "docs": ""})
	section := "options"
	flags := make([]completionFlag, 0, 28)
	maintenance := make([]string, 0, 16)
	for _, line := range strings.Split(help, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Service Management:" {
			section = "service"
			continue
		}
		if trimmed == "Maintenance:" {
			section = "maintenance"
			flags = append(flags, completionFlag{name: "maintenance", valueKind: "maintenance"})
			continue
		}
		if section == "options" {
			fields := strings.Fields(trimmed)
			if len(fields) == 0 || !strings.HasPrefix(fields[0], "--") {
				continue
			}
			name := strings.TrimPrefix(fields[0], "--")
			definition := completionFlag{name: name}
			if len(fields) > 1 {
				value := strings.Trim(fields[1], "[]")
				if name == "shell" {
					definition.valueKind = "shell"
				}
				switch strings.ToLower(value) {
				case "dir", "file":
					definition.valueKind = "files"
				case "addr", "port", "path":
					definition.valueKind = "plain"
				case "code":
					definition.values = []string{"auto", "en", "es", "fr", "de", "it", "ar"}
				case "mode":
					definition.values = wordsInParentheses(line)
				case "command":
					if name == "update" {
						definition.values = wordsInParentheses(line)
					}
				case "shell":
					definition.valueKind = "shell"
				}
			}
			if name == "maintenance" {
				definition.valueKind = "maintenance"
			}
			flags = append(flags, definition)
			continue
		}
		if section == "service" && strings.HasPrefix(trimmed, "--service ") {
			updated := false
			for index := range flags {
				if flags[index].name == "service" {
					flags[index].valueKind = "service"
					flags[index].values = wordsInBraces(trimmed)
					updated = true
				}
			}
			if !updated {
				flags = append(flags, completionFlag{name: "service", valueKind: "service", values: wordsInBraces(trimmed)})
			}
			continue
		}
		if section == "maintenance" && strings.HasPrefix(trimmed, "--maintenance ") {
			fields := strings.Fields(strings.TrimPrefix(trimmed, "--maintenance "))
			if len(fields) > 0 && !containsString(maintenance, fields[0]) {
				maintenance = append(maintenance, fields[0])
			}
		}
	}
	for index := range flags {
		if flags[index].name == "maintenance" {
			flags[index].values = maintenance
		}
		if flags[index].name == "color" || flags[index].name == "mode" {
			flags[index].values = wordsInParentheses(helpLine(help, "--"+flags[index].name))
		}
		if flags[index].name == "update" {
			flags[index].values = wordsInParentheses(helpLine(help, "--update"))
		}
		if flags[index].name == "service" {
			flags[index].valueKind = "service"
			flags[index].values = wordsInBraces(helpLine(help, "--service"))
		}
	}
	return completionSpec{flags: flags, maintenanceArgs: maintenanceCompletionValues(help, maintenance)}
}

func maintenanceCompletionValues(help string, commands []string) map[string][]string {
	values := make(map[string][]string, len(commands))
	for _, command := range commands {
		line := helpLine(help, "--maintenance "+command)
		switch command {
		case "mode":
			start := strings.IndexByte(line, '<')
			end := strings.IndexByte(line, '>')
			if start >= 0 && end > start {
				values[command] = strings.Split(line[start+1:end], "|")
			}
		case "tor", "data", "token":
			values[command] = wordsInBraces(line)
		}
	}
	return values
}

func helpLine(help, prefix string) string {
	for _, line := range strings.Split(help, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix+" ") {
			return line
		}
	}
	return ""
}

func wordsInParentheses(line string) []string {
	start := strings.IndexByte(line, '(')
	end := strings.IndexByte(line, ')')
	if start < 0 || end <= start {
		return nil
	}
	return splitHelpValues(line[start+1 : end])
}

func wordsInBraces(line string) []string {
	start := strings.IndexByte(line, '{')
	end := strings.IndexByte(line, '}')
	if start < 0 || end <= start {
		return nil
	}
	return splitHelpValues(line[start+1 : end])
}

func splitHelpValues(value string) []string {
	parts := strings.Split(value, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		candidate := strings.TrimSpace(part)
		if first, _, ok := strings.Cut(candidate, " "); ok {
			candidate = first
		}
		candidate = strings.TrimRight(candidate, ",;.)")
		if candidate != "" {
			values = append(values, candidate)
		}
	}
	return values
}

func serverMaintenanceValues(spec completionSpec, tokens []string) ([]string, bool) {
	for index, token := range tokens {
		if token != "--maintenance" || index+1 >= len(tokens) {
			continue
		}
		command := tokens[index+1]
		if children, found := spec.maintenanceArgs[command]; found && index+2 >= len(tokens) {
			return children, true
		}
	}
	return nil, false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func completionCommand(spec completionSpec, tokens []string) string {
	flags := make(map[string]completionFlag, len(spec.flags))
	for _, definition := range spec.flags {
		flags["--"+definition.name] = definition
	}
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if token == "--" {
			return ""
		}
		if strings.HasPrefix(token, "--") {
			name, _, hasValue := strings.Cut(token, "=")
			if definition, ok := flags[name]; ok && (definition.valueKind != "" || len(definition.values) > 0) && !hasValue {
				index++
			}
			continue
		}
		if strings.HasPrefix(token, "-") {
			continue
		}
		for _, command := range spec.commands {
			if token == command {
				return command
			}
		}
		return ""
	}
	return ""
}

func findCompletionFlag(spec completionSpec, name string) (completionFlag, bool) {
	name = strings.TrimLeft(name, "-")
	for _, definition := range spec.flags {
		if definition.name == name {
			return definition, true
		}
	}
	return completionFlag{}, false
}

func filterCompletionValues(values []string, prefix, flagName string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		candidate := value
		matchValue := value
		if flagName != "" {
			candidate = flagName + "=" + value
		}
		if strings.HasPrefix(strings.ToLower(matchValue), strings.ToLower(prefix)) {
			filtered = append(filtered, candidate)
		}
	}
	return filtered
}

func splitCompletionLine(line string, cursor int) ([]string, string) {
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(line) {
		cursor = len(line)
	}
	line = line[:cursor]
	var tokens []string
	var current strings.Builder
	var quote byte
	escaped := false
	started := false
	for index := 0; index < len(line); index++ {
		character := line[index]
		if escaped {
			current.WriteByte(character)
			escaped = false
			started = true
			continue
		}
		if character == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if character == quote {
				quote = 0
			} else {
				current.WriteByte(character)
			}
			started = true
			continue
		}
		if character == '\'' || character == '"' {
			quote = character
			started = true
			continue
		}
		if character == ' ' || character == '\t' || character == '\n' {
			if started {
				tokens = append(tokens, current.String())
				current.Reset()
				started = false
			}
			continue
		}
		current.WriteByte(character)
		started = true
	}
	if started {
		return tokens, current.String()
	}
	return tokens, ""
}

func cursorByteOffset(line string, cursor int, shellName string) int {
	if cursor < 0 {
		return 0
	}
	if cursor == 0 {
		return 0
	}
	if shellName == "bash" {
		if cursor > len(line) {
			return len(line)
		}
		return cursor
	}
	if shellName == "powershell" || shellName == "pwsh" {
		units := 0
		for byteIndex, character := range line {
			width := len(utf16.Encode([]rune{character}))
			if units+width > cursor {
				return byteIndex
			}
			units += width
			if units == cursor {
				return byteIndex + utf8.RuneLen(character)
			}
		}
		return len(line)
	}
	runeIndex := 0
	for byteIndex := range line {
		if runeIndex == cursor {
			return byteIndex
		}
		runeIndex++
	}
	return len(line)
}

func programmableShellNames() []string {
	return []string{"bash", "zsh", "fish", "powershell", "pwsh"}
}

func supportedShellNames() []string {
	return []string{"bash", "zsh", "fish", "sh", "dash", "ksh", "powershell", "pwsh"}
}

func clientConfigProfiles() []string {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil
	}
	directory := filepath.Join(root, "apimgr", "zipcodes")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	profiles := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		extension := filepath.Ext(name)
		if extension == ".yml" || extension == ".yaml" {
			profiles = append(profiles, strings.TrimSuffix(name, extension))
		}
	}
	sort.Strings(profiles)
	return profiles
}

func completionFiles(prefix string) []string {
	directory, base := filepath.Split(prefix)
	if directory == "" {
		directory = "."
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	values := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") && !strings.HasPrefix(base, ".") {
			continue
		}
		if !strings.HasPrefix(entry.Name(), base) {
			continue
		}
		value := filepath.Join(directory, entry.Name())
		if directory == "." {
			value = entry.Name()
		}
		if entry.IsDir() {
			value += string(os.PathSeparator)
		}
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}

func completionScript(shellName, binaryName string) (string, error) {
	command := shellQuote(binaryName)
	functionName := "_" + shellIdentifier(filepath.Base(binaryName)) + "_completion"
	switch shellName {
	case "bash":
		return fmt.Sprintf("%s() {\n  local output\n  output=$(%s --shell __complete \"$COMP_LINE\" \"$COMP_POINT\" bash)\n  COMPREPLY=()\n  if [[ -n \"$output\" ]]; then mapfile -t COMPREPLY <<< \"$output\"; fi\n}\ncomplete -F %s -- %s\n", functionName, command, functionName, command), nil
	case "zsh":
		return fmt.Sprintf("#compdef %s\n%s() {\n  local -a candidates\n  candidates=(\"${(@f)$(%s --shell __complete \"$BUFFER\" \"$CURSOR\" zsh)}\")\n  compadd -U -- \"${candidates[@]}\"\n}\ncompdef %s %s\n", command, functionName, command, functionName, command), nil
	case "fish":
		fishCommand := fishQuote(binaryName)
		return fmt.Sprintf("complete -c %s -f -a \"(%s --shell __complete (commandline --current-process) (string length -- (commandline --current-process)) fish)\"\n", fishCommand, fishCommand), nil
	case "powershell", "pwsh":
		psCommand := powershellQuote(binaryName)
		return fmt.Sprintf("Register-ArgumentCompleter -CommandName %s -ScriptBlock {\n  param($wordToComplete, $commandAst, $cursorPosition)\n  $line = $commandAst.ToString()\n  if ($wordToComplete.Length -eq 0 -and $cursorPosition -ge $line.Length) {\n    $line += ' '\n    $cursorPosition = $line.Length\n  }\n  & %s --shell __complete $line $cursorPosition powershell | Where-Object { $_.StartsWith($wordToComplete, [System.StringComparison]::OrdinalIgnoreCase) } | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, [System.Management.Automation.CompletionResultType]::ParameterValue, $_) }\n}\n", psCommand, psCommand), nil
	default:
		return "", fmt.Errorf("unsupported shell %q", shellName)
	}
}

func fishQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
}

func powershellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
