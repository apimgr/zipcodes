package command

const (
	APICommand    = "api"
	FlagHelp      = "help"
	FlagVersion   = "version"
	FlagShell     = "shell"
	FlagServer    = "server"
	FlagToken     = "token"
	FlagTokenFile = "token-file"
	FlagConfig    = "config"
	FlagFormat    = "format"
	FlagLimit     = "limit"
	FlagColor     = "color"
	FlagLanguage  = "lang"
	FlagDebug     = "debug"
	FlagUpdate    = "update"
)

type Definition struct {
	Name    string
	Usage   string
	HelpKey string
}

type FlagDefinition struct {
	Name      string
	Values    []string
	ValueKind string
}

var zipCommands = [...]Definition{
	{Name: "lookup", Usage: "lookup ZIPCODE", HelpKey: "command_lookup"},
	{Name: "search", Usage: "search QUERY", HelpKey: "command_search"},
	{Name: "nearby", Usage: "nearby ZIPCODE [MILES]", HelpKey: "command_nearby"},
	{Name: "city", Usage: "city CITY", HelpKey: "command_city"},
	{Name: "state", Usage: "state STATE", HelpKey: "command_state"},
	{Name: "autocomplete", Usage: "autocomplete QUERY", HelpKey: "command_autocomplete"},
	{Name: "stats", Usage: "stats", HelpKey: "command_stats"},
	{Name: "random", Usage: "random", HelpKey: "command_random"},
	{Name: "dataset", Usage: "dataset", HelpKey: "command_dataset"},
}

var clientFlags = [...]FlagDefinition{
	{Name: FlagHelp},
	{Name: FlagVersion},
	{Name: FlagShell, ValueKind: "shell"},
	{Name: FlagServer, ValueKind: "plain"},
	{Name: FlagToken, ValueKind: "plain"},
	{Name: FlagTokenFile, ValueKind: "files"},
	{Name: FlagConfig, ValueKind: "profiles"},
	{Name: FlagFormat, Values: []string{"table", "json", "plain"}},
	{Name: FlagLimit, ValueKind: "plain"},
	{Name: FlagColor, Values: []string{"auto", "on", "off"}},
	{Name: FlagLanguage, Values: []string{"auto", "en", "es", "fr", "de", "it", "ar"}},
	{Name: FlagDebug, Values: []string{"true", "false", "yes", "no", "on", "off"}},
	{Name: FlagUpdate, Values: []string{"check", "yes"}},
}

func Definitions() []Definition {
	return append([]Definition(nil), zipCommands[:]...)
}

func FlagDefinitions() []FlagDefinition {
	definitions := make([]FlagDefinition, len(clientFlags))
	copy(definitions, clientFlags[:])
	for index := range definitions {
		definitions[index].Values = append([]string(nil), clientFlags[index].Values...)
	}
	return definitions
}

func Names() []string {
	names := make([]string, 0, len(zipCommands))
	for _, definition := range zipCommands {
		names = append(names, definition.Name)
	}
	return names
}

func IsZIP(value string) bool {
	for _, definition := range zipCommands {
		if definition.Name == value {
			return true
		}
	}
	return false
}
