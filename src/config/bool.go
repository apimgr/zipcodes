package config

import (
	"fmt"
	"log"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
)

var truthyValues = map[string]bool{
	"1": true, "y": true, "t": true,
	"yes": true, "true": true, "on": true, "ok": true,
	"enable": true, "enabled": true,
	"yep": true, "yup": true, "yeah": true,
	"aye": true, "si": true, "oui": true, "da": true, "hai": true,
	"affirmative": true, "accept": true, "allow": true, "grant": true,
	"sure": true, "totally": true,
}

var falsyValues = map[string]bool{
	"0": true, "n": true, "f": true,
	"no": true, "false": true, "off": true,
	"disable": true, "disabled": true,
	"nope": true, "nah": true, "nay": true,
	"nein": true, "non": true, "niet": true, "iie": true, "lie": true,
	"negative": true, "reject": true, "block": true, "revoke": true,
	"deny": true, "never": true, "noway": true, "none": true,
}

var warnedInvalidBools sync.Map

// ParseBool parses the application's accepted truthy and falsy values.
// An empty value uses defaultVal; any other unknown value returns an error.
func ParseBool(value string, defaultVal bool) (bool, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return defaultVal, nil
	}
	if truthyValues[value] {
		return true, nil
	}
	if falsyValues[value] {
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean value: %q", value)
}

// ParseBoolOrDefault parses configuration input and uses the default after
// warning once per setting when the value is invalid.
func ParseBoolOrDefault(name, value string, defaultVal bool) bool {
	parsed, err := ParseBool(value, defaultVal)
	if err == nil {
		return parsed
	}
	if _, loaded := warnedInvalidBools.LoadOrStore(name, struct{}{}); !loaded {
		slog.Warn("invalid boolean, using default", "setting", name, "value", value, "default", defaultVal)
	}
	return defaultVal
}

// IsTruthy reports whether value is one of the accepted truthy values.
func IsTruthy(value string) bool {
	return truthyValues[strings.ToLower(strings.TrimSpace(value))]
}

// IsFalsy reports whether value is one of the accepted falsy values.
func IsFalsy(value string) bool {
	return falsyValues[strings.ToLower(strings.TrimSpace(value))]
}

// NormalizeBooleanValues converts boolean-typed fields in decoded YAML maps
// through the shared parser, using the supplied struct's values as defaults.
func NormalizeBooleanValues(values map[string]any, schema, defaults any) map[string]any {
	return NormalizeBooleanValuesWithSources(values, schema, defaults, nil)
}

// NormalizeBooleanValuesWithSources also reports the effective source location
// for invalid values when source files are available.
func NormalizeBooleanValuesWithSources(values map[string]any, schema, defaults any, sources []string) map[string]any {
	if values == nil || schema == nil {
		return values
	}
	typ := reflect.TypeOf(schema)
	defaultValue := reflect.ValueOf(defaults)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if defaultValue.IsValid() && defaultValue.Kind() == reflect.Pointer && !defaultValue.IsNil() {
		defaultValue = defaultValue.Elem()
	}
	normalized, ok := normalizeConfigBooleanValues(values, typ, defaultValue, "", sources).(map[string]any)
	if !ok {
		return values
	}
	return normalized
}

func normalizeConfigBooleanValues(value any, valueType reflect.Type, defaults reflect.Value, path string, sources []string) any {
	for valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
		if defaults.IsValid() && defaults.Kind() == reflect.Pointer && !defaults.IsNil() {
			defaults = defaults.Elem()
		} else {
			defaults = reflect.Value{}
		}
	}
	if valueType == reflect.TypeOf(SchedulerConfig{}) {
		values, ok := value.(map[string]any)
		if !ok {
			return value
		}
		defaultTasks := DefaultConfig().Server.Scheduler.Tasks
		for name, child := range values {
			if name == "timezone" || name == "catch_up_window" {
				continue
			}
			taskPath := name
			if path != "" {
				taskPath = path + "." + name
			}
			if name == "tasks" {
				tasks, ok := child.(map[string]any)
				if !ok {
					continue
				}
				for taskName, taskValue := range tasks {
					var defaultTask reflect.Value
					if task, exists := defaultTasks[taskName]; exists {
						defaultTask = reflect.ValueOf(task)
					}
					tasks[taskName] = normalizeConfigBooleanValues(taskValue, reflect.TypeOf(ScheduledTaskConfig{}), defaultTask, taskPath+"."+taskName, sources)
				}
				continue
			}
			var defaultTask reflect.Value
			if task, exists := defaultTasks[name]; exists {
				defaultTask = reflect.ValueOf(task)
			}
			values[name] = normalizeConfigBooleanValues(child, reflect.TypeOf(ScheduledTaskConfig{}), defaultTask, taskPath, sources)
		}
		return values
	}
	switch valueType.Kind() {
	case reflect.Struct:
		values, ok := value.(map[string]any)
		if !ok {
			return value
		}
		for index := 0; index < valueType.NumField(); index++ {
			field := valueType.Field(index)
			if !field.IsExported() {
				continue
			}
			name := strings.Split(field.Tag.Get("yaml"), ",")[0]
			if name == "-" {
				continue
			}
			if name == "" {
				name = strings.ToLower(field.Name)
			}
			child, exists := values[name]
			if !exists {
				continue
			}
			var defaultChild reflect.Value
			if defaults.IsValid() && defaults.Kind() == reflect.Struct {
				defaultChild = defaults.Field(index)
			}
			childPath := name
			if path != "" {
				childPath = path + "." + name
			}
			values[name] = normalizeConfigBooleanValues(child, field.Type, defaultChild, childPath, sources)
		}
		return values
	case reflect.Map:
		values, ok := value.(map[string]any)
		if !ok || valueType.Key().Kind() != reflect.String {
			return value
		}
		for key, child := range values {
			var defaultChild reflect.Value
			if defaults.IsValid() && defaults.Kind() == reflect.Map {
				defaultChild = defaults.MapIndex(reflect.ValueOf(key).Convert(defaults.Type().Key()))
			}
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			values[key] = normalizeConfigBooleanValues(child, valueType.Elem(), defaultChild, childPath, sources)
		}
		return values
	case reflect.Slice, reflect.Array:
		values, ok := value.([]any)
		if !ok {
			return value
		}
		for index, child := range values {
			var defaultChild reflect.Value
			if defaults.IsValid() && (defaults.Kind() == reflect.Slice || defaults.Kind() == reflect.Array) && index < defaults.Len() {
				defaultChild = defaults.Index(index)
			}
			values[index] = normalizeConfigBooleanValues(child, valueType.Elem(), defaultChild, fmt.Sprintf("%s[%d]", path, index), sources)
		}
		return values
	case reflect.Bool:
		if _, ok := value.(bool); ok {
			return value
		}
		defaultValue := false
		if defaults.IsValid() && defaults.Kind() == reflect.Bool {
			defaultValue = defaults.Bool()
		}
		if value == nil {
			parsed, _ := ParseBool("", defaultValue)
			return parsed
		}
		if path == "" {
			path = "configuration.boolean"
		}
		parsed := parseBoolOrDefaultWithSources(path, fmt.Sprint(value), defaultValue, sources)
		return parsed
	}
	return value
}

func parseBoolOrDefaultWithSources(name, value string, defaultValue bool, sources []string) bool {
	parsed, err := ParseBool(value, defaultValue)
	if err == nil {
		return parsed
	}
	if _, loaded := warnedInvalidBools.LoadOrStore(name, struct{}{}); loaded {
		return defaultValue
	}
	if sourcePath, line, ok := findConfigKeyLocation(sources, name); ok {
		log.Printf("Warning: invalid boolean configuration value in %s:%d: %s; using default", filepath.Base(sourcePath), line, name)
		return defaultValue
	}
	slog.Warn("invalid boolean, using default", "setting", name, "value", value, "default", defaultValue)
	return defaultValue
}
