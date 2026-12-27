package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

var (
	validationRunMu      sync.Mutex
	validationSourceMu   sync.RWMutex
	validationSources    []string
	invalidTypeScopeMu   sync.Mutex
	invalidTypeWarningMu sync.Mutex
	invalidTypeWarnings  = map[string]struct{}{}
	validationPathRE     = regexp.MustCompile(`[a-z][a-z0-9_]*(?:\.[A-Za-z0-9_:-]+)+(?:\[\d+\])?(?:\.[A-Za-z0-9_:-]+(?:\[\d+\])?)*`)
	validationPathPartRE = regexp.MustCompile(`([^.\[\]]+)(?:\[(\d+)\])?`)
)

const configPathIndexPrefix = "\x00index:"

func beginInvalidTypeWarningScope() func() {
	invalidTypeScopeMu.Lock()
	resetInvalidTypeWarnings()
	return func() {
		resetInvalidTypeWarnings()
		invalidTypeScopeMu.Unlock()
	}
}

func validateConfigWithSources(cfg *ServerConfig, serverPath string) {
	validationRunMu.Lock()
	defer validationRunMu.Unlock()
	sources := configValidationSources(serverPath)
	validationSourceMu.Lock()
	previous := validationSources
	validationSources = sources
	validationSourceMu.Unlock()
	defer func() {
		validationSourceMu.Lock()
		validationSources = previous
		validationSourceMu.Unlock()
	}()
	validateConfig(cfg)
}

func configValidationSources(serverPath string) []string {
	dropins, _ := migrationDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(serverPath), false))
	sources := append([]string{serverPath}, dropins...)
	return append(sources, filepath.Join(filepath.Dir(serverPath), "secrets.yml"))
}

func logConfigValidationWarning(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	validationSourceMu.RLock()
	sources := append([]string(nil), validationSources...)
	validationSourceMu.RUnlock()
	logConfigValidationWarningWithSources(message, sources)
}

func logConfigValidationWarningWithSources(message string, sources []string) {
	for _, key := range validationPathRE.FindAllString(message, -1) {
		if path, line, ok := findConfigKeyLocation(sources, key); ok {
			if invalidTypeWarningWasLogged(path, line, key) {
				return
			}
			log.Printf("%s in %s:%d: %s", message, filepath.Base(path), line, key)
			return
		}
	}
	log.Print(message)
}

func logConfigValidationWarningAtPath(pathParts []string, format string, args ...any) {
	validationSourceMu.RLock()
	sources := append([]string(nil), validationSources...)
	validationSourceMu.RUnlock()
	logConfigValidationWarningAtPathWithSources(pathParts, sources, format, args...)
}

func logConfigValidationWarningAtPathWithSources(pathParts []string, sources []string, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	key := formatConfigPath(pathParts)
	if path, line, ok := findConfigPathLocation(sources, pathParts); ok {
		if invalidTypeWarningWasLogged(path, line, key) {
			return
		}
		log.Printf("%s in %s:%d: %q", message, filepath.Base(path), line, key)
		return
	}
	log.Printf("%s; configuration key %q", message, key)
}

func formatConfigPath(parts []string) string {
	var path strings.Builder
	for _, part := range parts {
		if strings.HasPrefix(part, configPathIndexPrefix) {
			path.WriteByte('[')
			path.WriteString(strings.TrimPrefix(part, configPathIndexPrefix))
			path.WriteByte(']')
			continue
		}
		if path.Len() > 0 {
			path.WriteByte('.')
		}
		path.WriteString(part)
	}
	return path.String()
}

type duplicateConfigKey struct {
	path string
	line int
}

type duplicateConfigValue struct{}

func decodeConfigMap(data []byte, sourcePath string, reportDuplicates bool) (map[string]any, error) {
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil {
		return nil, fmt.Errorf("invalid YAML in %s", filepath.Base(sourcePath))
	}
	duplicates := make([]duplicateConfigKey, 0)
	if len(document.Content) > 0 {
		sanitizeDuplicateConfigKeys(document.Content[0], nil, &duplicates)
	}
	if reportDuplicates {
		for _, duplicate := range duplicates {
			log.Printf("Warning: duplicate configuration key in %s:%d: %s; using default", filepath.Base(sourcePath), duplicate.line, duplicate.path)
		}
	}
	var values map[string]any
	if len(document.Content) == 0 || document.Content[0] == nil {
		return map[string]any{}, nil
	}
	if document.Content[0].Decode(&values) != nil {
		return nil, fmt.Errorf("invalid configuration values in %s", filepath.Base(sourcePath))
	}
	if values == nil {
		return map[string]any{}, nil
	}
	for _, duplicate := range duplicates {
		setDuplicateConfigValue(values, duplicate.path)
	}
	return values, nil
}

func setDuplicateConfigValue(root map[string]any, dottedPath string) {
	parts := make([]string, 0, strings.Count(dottedPath, ".")+1)
	for _, match := range validationPathPartRE.FindAllStringSubmatch(dottedPath, -1) {
		parts = append(parts, match[1])
		if match[2] != "" {
			parts = append(parts, configPathIndexPrefix+match[2])
		}
	}
	setDuplicateConfigValueAt(root, parts)
}

func setDuplicateConfigValueAt(current any, parts []string) {
	if current == nil || len(parts) == 0 {
		return
	}
	part := parts[0]
	if strings.HasPrefix(part, "#") {
		values, ok := current.([]any)
		index, err := strconv.Atoi(strings.TrimPrefix(part, "#"))
		if !ok || err != nil || index < 0 || index >= len(values) {
			return
		}
		if len(parts) == 1 {
			values[index] = duplicateConfigValue{}
			return
		}
		setDuplicateConfigValueAt(values[index], parts[1:])
		return
	}
	values, ok := current.(map[string]any)
	if !ok {
		return
	}
	if len(parts) == 1 {
		values[part] = duplicateConfigValue{}
		return
	}
	setDuplicateConfigValueAt(values[part], parts[1:])
}

func sanitizeDuplicateConfigKeys(node *yaml.Node, parent []string, duplicates *[]duplicateConfigKey) {
	if node == nil {
		return
	}
	if node.Kind == yaml.AliasNode {
		sanitizeDuplicateConfigKeys(node.Alias, parent, duplicates)
		return
	}
	if node.Kind == yaml.SequenceNode {
		for index, child := range node.Content {
			sanitizeDuplicateConfigKeys(child, appendConfigPathIndex(parent, index), duplicates)
		}
		return
	}
	if node.Kind != yaml.MappingNode {
		return
	}
	seen := make(map[string]int, len(node.Content)/2)
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if keyNode.Kind != yaml.ScalarNode {
			index += 2
			continue
		}
		key := keyNode.Value
		firstPair, exists := seen[key]
		if !exists {
			seen[key] = index
			index += 2
			continue
		}
		firstValue := node.Content[firstPair+1]
		if firstValue.Kind == yaml.MappingNode && valueNode.Kind == yaml.MappingNode {
			firstValue.Content = append(firstValue.Content, valueNode.Content...)
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		path := append(append([]string(nil), parent...), key)
		pathText := strings.Join(path, ".")
		alreadyReported := false
		for _, duplicate := range *duplicates {
			if duplicate.path == pathText {
				alreadyReported = true
				break
			}
		}
		if !alreadyReported {
			*duplicates = append(*duplicates, duplicateConfigKey{path: pathText, line: keyNode.Line})
		}
		*firstValue = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null", Line: firstValue.Line, Column: firstValue.Column}
		node.Content = append(node.Content[:index], node.Content[index+2:]...)
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode := node.Content[index]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		sanitizeDuplicateConfigKeys(node.Content[index+1], append(append([]string(nil), parent...), keyNode.Value), duplicates)
	}
}

func appendConfigPathIndex(path []string, index int) []string {
	indexed := append([]string(nil), path...)
	if len(indexed) == 0 {
		return indexed
	}
	indexed[len(indexed)-1] = fmt.Sprintf("%s[%d]", indexed[len(indexed)-1], index)
	return indexed
}

type unknownConfigKey struct {
	line int
	path string
}

func warnUnknownConfigFile(path string, schema any) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("Warning: could not inspect configuration keys in %s", filepath.Base(path))
		return
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil || len(document.Content) == 0 {
		return
	}
	root := document.Content[0]
	unknown := findUnknownConfigKeys(root, reflect.TypeOf(schema), "")
	for _, key := range unknown {
		log.Printf("Warning: unknown configuration key in %s:%d: %s", filepath.Base(path), key.line, key.path)
	}
}

func findUnknownConfigKeys(node *yaml.Node, schema reflect.Type, prefix string) []unknownConfigKey {
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if node == nil || schema == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		return findUnknownConfigKeys(node.Alias, schema, prefix)
	}
	if schema.Kind() == reflect.Interface || schema.Kind() == reflect.Map {
		return nil
	}
	if schema.Kind() == reflect.Slice || schema.Kind() == reflect.Array {
		var result []unknownConfigKey
		for index, child := range node.Content {
			result = append(result, findUnknownConfigKeys(child, schema.Elem(), fmt.Sprintf("%s[%d]", prefix, index))...)
		}
		return result
	}
	if schema.Kind() != reflect.Struct || node.Kind != yaml.MappingNode {
		return nil
	}
	if schema == reflect.TypeOf(SchedulerConfig{}) {
		return findUnknownSchedulerKeys(node, prefix)
	}
	var result []unknownConfigKey
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		path := keyNode.Value
		if prefix != "" {
			path = prefix + "." + path
		}
		field, ok := configYAMLField(schema, keyNode.Value)
		if !ok && schema == reflect.TypeOf(ServerSettingsConfig{}) && keyNode.Value == "scheduler" {
			result = append(result, findUnknownSchedulerKeys(valueNode, path)...)
			continue
		}
		if !ok && schema == reflect.TypeOf(ServerSettingsConfig{}) && keyNode.Value == "notifications" {
			result = append(result, findUnknownConfigKeys(valueNode, reflect.TypeOf(ServerNotificationsConfig{}), path)...)
			continue
		}
		if !ok && schema == reflect.TypeOf(SecretServerConfig{}) && keyNode.Value == "notifications" {
			result = append(result, findUnknownConfigKeys(valueNode, reflect.TypeOf(SecretNotificationsConfig{}), path)...)
			continue
		}
		if !ok {
			result = append(result, unknownConfigKey{line: keyNode.Line, path: path})
			continue
		}
		result = append(result, findUnknownConfigKeys(valueNode, field.Type, path)...)
	}
	return result
}

func findUnknownSchedulerKeys(node *yaml.Node, prefix string) []unknownConfigKey {
	knownTasks := DefaultConfig().Server.Scheduler.Tasks
	var result []unknownConfigKey
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		path := keyNode.Value
		if prefix != "" {
			path = prefix + "." + path
		}
		if keyNode.Value == "timezone" || keyNode.Value == "catch_up_window" {
			continue
		}
		if keyNode.Value == "tasks" {
			for taskIndex := 0; taskIndex+1 < len(valueNode.Content); taskIndex += 2 {
				taskKey, taskValue := valueNode.Content[taskIndex], valueNode.Content[taskIndex+1]
				taskPath := path + "." + taskKey.Value
				if _, known := knownTasks[taskKey.Value]; !known {
					result = append(result, unknownConfigKey{line: taskKey.Line, path: taskPath})
					continue
				}
				result = append(result, findUnknownConfigKeys(taskValue, reflect.TypeOf(ScheduledTaskConfig{}), taskPath)...)
			}
			continue
		}
		if _, exists := knownTasks[keyNode.Value]; !exists {
			result = append(result, unknownConfigKey{line: keyNode.Line, path: path})
			continue
		}
		result = append(result, findUnknownConfigKeys(valueNode, reflect.TypeOf(ScheduledTaskConfig{}), path)...)
	}
	return result
}

func configYAMLField(schema reflect.Type, name string) (reflect.StructField, bool) {
	for index := 0; index < schema.NumField(); index++ {
		field := schema.Field(index)
		if field.PkgPath != "" {
			continue
		}
		tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if tag == "-" {
			continue
		}
		if tag == "" {
			tag = strings.ToLower(field.Name)
		}
		if tag == name {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

func normalizeInvalidConfigTypes(values, defaults map[string]any, schema reflect.Type, serverPath, dropinDirectory string) {
	dropins, err := migrationDropins(dropinDirectory)
	if err != nil {
		return
	}
	sources := append([]string{serverPath}, dropins...)
	normalizeConfigStruct(values, defaults, schema, "", sources)
}

func normalizeConfigStruct(values, defaults map[string]any, schema reflect.Type, prefix string, sources []string) {
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if schema == nil || schema.Kind() != reflect.Struct {
		return
	}
	for index := 0; index < schema.NumField(); index++ {
		field := schema.Field(index)
		if field.PkgPath != "" {
			continue
		}
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		current, exists := values[name]
		if !exists {
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		defaultValue, hasDefault := defaults[name]
		normalized, valid := normalizeConfigValue(current, defaultValue, hasDefault, field.Type, path, sources)
		if !valid {
			if hasDefault {
				values[name] = cloneYAMLValue(defaultValue)
			} else {
				delete(values, name)
			}
			continue
		}
		values[name] = normalized
	}
}

func normalizeConfigValue(value, defaultValue any, hasDefault bool, schema reflect.Type, path string, sources []string) (any, bool) {
	if _, duplicate := value.(duplicateConfigValue); duplicate {
		return defaultValue, false
	}
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if value == nil && hasDefault && defaultValue == nil {
		if _, _, configured := findConfigKeyLocation(sources, path); !configured {
			return defaultValue, true
		}
	}
	if value == nil || schema == nil || !configValueMatchesType(value, schema) {
		logInvalidConfigType(path, sources)
		return defaultValue, false
	}
	switch schema.Kind() {
	case reflect.Struct:
		currentMap, _ := value.(map[string]any)
		defaultMap, _ := defaultValue.(map[string]any)
		normalizeConfigStruct(currentMap, defaultMap, schema, path, sources)
		return currentMap, true
	case reflect.Map:
		currentMap, _ := value.(map[string]any)
		defaultMap, _ := defaultValue.(map[string]any)
		for key, item := range currentMap {
			defaultItem, exists := defaultMap[key]
			normalized, valid := normalizeConfigValue(item, defaultItem, exists, schema.Elem(), path+"."+key, sources)
			if !valid && !exists {
				delete(currentMap, key)
				continue
			}
			currentMap[key] = normalized
		}
		return currentMap, true
	case reflect.Slice, reflect.Array:
		currentSlice, _ := value.([]any)
		defaultSlice, _ := defaultValue.([]any)
		for index, item := range currentSlice {
			var fallback any
			hasFallback := index < len(defaultSlice)
			if hasFallback {
				fallback = defaultSlice[index]
			}
			normalized, valid := normalizeConfigValue(item, fallback, hasFallback, schema.Elem(), fmt.Sprintf("%s[%d]", path, index), sources)
			if !valid && !hasFallback {
				currentSlice[index] = reflect.Zero(schema.Elem()).Interface()
				continue
			}
			currentSlice[index] = normalized
		}
		return currentSlice, true
	default:
		return value, true
	}
}

func configValueMatchesType(value any, schema reflect.Type) bool {
	switch schema.Kind() {
	case reflect.Interface:
		return true
	case reflect.Struct:
		_, ok := value.(map[string]any)
		return ok
	case reflect.Map:
		_, ok := value.(map[string]any)
		return ok
	case reflect.Slice, reflect.Array:
		_, ok := value.([]any)
		return ok
	case reflect.String:
		_, ok := value.(string)
		return ok
	case reflect.Bool:
		if _, ok := value.(bool); ok {
			return true
		}
		if text, ok := value.(string); ok {
			_, err := ParseBool(text, false)
			return err == nil
		}
		return false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		switch value.(type) {
		case int, int8, int16, int32, int64:
			return true
		default:
			return false
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		switch value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return true
		default:
			return false
		}
	case reflect.Float32, reflect.Float64:
		switch value.(type) {
		case int, int8, int16, int32, int64, float32, float64:
			return true
		default:
			return false
		}
	default:
		return true
	}
}

func logInvalidConfigType(key string, sources []string) {
	if path, line, ok := findConfigKeyLocation(sources, key); ok {
		if markInvalidTypeWarning(path, line, key) {
			return
		}
		log.Printf("Warning: invalid configuration value in %s:%d: %s; using default", filepath.Base(path), line, key)
		return
	}
	if markInvalidTypeWarning("", 0, key) {
		return
	}
	log.Printf("Warning: invalid configuration value for %s; using default", key)
}

func invalidTypeWarningIdentity(path string, line int, key string) string {
	return filepath.Clean(path) + ":" + strconv.Itoa(line) + ":" + key
}

func markInvalidTypeWarning(path string, line int, key string) bool {
	identity := invalidTypeWarningIdentity(path, line, key)
	invalidTypeWarningMu.Lock()
	defer invalidTypeWarningMu.Unlock()
	if _, exists := invalidTypeWarnings[identity]; exists {
		return true
	}
	invalidTypeWarnings[identity] = struct{}{}
	return false
}

func invalidTypeWarningWasLogged(path string, line int, key string) bool {
	identity := invalidTypeWarningIdentity(path, line, key)
	invalidTypeWarningMu.Lock()
	defer invalidTypeWarningMu.Unlock()
	_, exists := invalidTypeWarnings[identity]
	return exists
}

func resetInvalidTypeWarnings() {
	invalidTypeWarningMu.Lock()
	invalidTypeWarnings = map[string]struct{}{}
	invalidTypeWarningMu.Unlock()
}

func findConfigKeyLocation(sources []string, dottedPath string) (string, int, bool) {
	parts := make([]string, 0, strings.Count(dottedPath, ".")+1)
	for _, match := range validationPathPartRE.FindAllStringSubmatch(dottedPath, -1) {
		parts = append(parts, match[1])
		if match[2] != "" {
			parts = append(parts, configPathIndexPrefix+match[2])
		}
	}
	return findConfigPathLocation(sources, parts)
}

func findConfigPathLocation(sources, parts []string) (string, int, bool) {
	var foundPath string
	var foundLine int
	for _, path := range sources {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var document yaml.Node
		if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
			continue
		}
		if node := findConfigPathNode(document.Content[0], parts); node != nil {
			foundPath = path
			foundLine = node.Line
		}
	}
	return foundPath, foundLine, foundPath != ""
}

func findConfigPathNode(node *yaml.Node, parts []string) *yaml.Node {
	if node == nil || len(parts) == 0 {
		return node
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind == yaml.SequenceNode && strings.HasPrefix(parts[0], configPathIndexPrefix) {
		index, err := strconv.Atoi(strings.TrimPrefix(parts[0], configPathIndexPrefix))
		if err != nil || index < 0 || index >= len(node.Content) {
			return nil
		}
		return findConfigPathNode(node.Content[index], parts[1:])
	}
	if node.Kind == yaml.MappingNode {
		for count := len(parts); count > 0; count-- {
			key := strings.Join(parts[:count], ".")
			for index := 0; index+1 < len(node.Content); index += 2 {
				if node.Content[index].Value == key {
					return findConfigPathNode(node.Content[index+1], parts[count:])
				}
			}
		}
	}
	return nil
}
