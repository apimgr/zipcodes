package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

// StartupSettings contains the small set of configuration values needed
// before the server's full configuration is loaded.
type StartupSettings struct {
	Port      string
	Address   string
	Daemonize bool
	PIDFile   bool
}

type startupBooleanValue struct {
	value   any
	present bool
}

func (value *startupBooleanValue) UnmarshalYAML(node *yaml.Node) error {
	value.present = true
	return node.Decode(&value.value)
}

func parseStartupBoolean(value any, defaultValue bool) bool {
	parsed, err := ParseBool(fmt.Sprint(value), defaultValue)
	if err != nil {
		return defaultValue
	}
	return parsed
}

// LoadStartupSettings reads only the startup fields from server.yml and its
// ordered YAML drop-ins. Invalid YAML documents are skipped for this early
// read; the regular configuration load reports them later.
func LoadStartupSettings(path string) StartupSettings {
	settings := StartupSettings{Address: "[::]", PIDFile: true}
	read := func(file string) {
		data, err := os.ReadFile(file)
		if err != nil {
			return
		}
		var values struct {
			Server struct {
				Port      *string             `yaml:"port"`
				Address   *string             `yaml:"address"`
				Daemonize startupBooleanValue `yaml:"daemonize"`
				PIDFile   startupBooleanValue `yaml:"pidfile"`
			} `yaml:"server"`
		}
		if yaml.Unmarshal(data, &values) != nil {
			return
		}
		if values.Server.Port != nil {
			settings.Port = *values.Server.Port
		}
		if values.Server.Address != nil {
			settings.Address = *values.Server.Address
		}
		if values.Server.Daemonize.present {
			settings.Daemonize = parseStartupBoolean(values.Server.Daemonize.value, false)
		}
		if values.Server.PIDFile.present {
			settings.PIDFile = parseStartupBoolean(values.Server.PIDFile.value, true)
		}
	}
	read(path)
	directory := projectpaths.ResolveConfigDropInDir(filepath.Dir(path), true)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return settings
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || (filepath.Ext(name) != ".yml" && filepath.Ext(name) != ".yaml") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".orig") {
			continue
		}
		file := filepath.Join(directory, name)
		resolved, err := filepath.EvalSymlinks(file)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(directory, resolved)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		read(resolved)
	}
	return settings
}
