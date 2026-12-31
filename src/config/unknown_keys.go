package config

import (
	"bytes"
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
	validationCaptureMu  sync.Mutex
	validationCapture    *validationCaptureState
	invalidTypeScopeMu   sync.Mutex
	invalidTypeWarningMu sync.Mutex
	invalidTypeWarnings  = map[string]struct{}{}
	validationPathRE     = regexp.MustCompile(`[a-z][a-z0-9_]*(?:\.[A-Za-z0-9_:-]+)+(?:\[\d+\])?(?:\.[A-Za-z0-9_:-]+(?:\[\d+\])?)*`)
	validationPathPartRE = regexp.MustCompile(`([^.\[\]]+)(?:\[(\d+)\])?`)
)

const configPathIndexPrefix = "\x00index:"

type validationCaptureState struct {
	paths    map[string]struct{}
	suppress bool
}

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
	original := cloneServerConfig(cfg)
	paths := captureValidationPaths(false, func() { validateConfig(cfg) })
	for path := range paths {
		parts := configPathParts(path)
		schema := configSchemaAtPath(reflect.TypeOf(ServerConfig{}), parts)
		if schema == nil {
			continue
		}
		current, found := serverConfigValueAtPath(cfg, parts)
		if !found {
			continue
		}
		var validatedCandidate any
		fallback, found := lowerConfigValue(path, sources, current, true, schema, func(candidate any) bool {
			if !configValueMatchesType(candidate, schema) {
				return false
			}
			probe := cloneServerConfig(original)
			if !setServerConfigValueAtPath(probe, parts, candidate) {
				return false
			}
			invalid := captureValidationPaths(true, func() { validateConfig(probe) })
			_, rejected := invalid[path]
			if !rejected && schema.Kind() != reflect.Map && schema.Kind() != reflect.Struct {
				validatedCandidate, _ = serverConfigValueAtPath(probe, parts)
			}
			return !rejected
		})
		if found {
			if validatedCandidate != nil {
				fallback = validatedCandidate
			}
			setServerConfigValueAtPath(cfg, parts, fallback)
		}
	}
	syncConfigAliases(cfg)
}

func captureValidationPaths(suppress bool, run func()) map[string]struct{} {
	state := &validationCaptureState{paths: make(map[string]struct{}), suppress: suppress}
	validationCaptureMu.Lock()
	previous := validationCapture
	validationCapture = state
	validationCaptureMu.Unlock()
	run()
	validationCaptureMu.Lock()
	validationCapture = previous
	validationCaptureMu.Unlock()
	return state.paths
}

func recordInvalidValidationPath(path string, message string) bool {
	lower := strings.ToLower(message)
	if !strings.Contains(lower, "invalid") && !strings.Contains(lower, "overly broad") && !strings.Contains(lower, "skipping") && !strings.Contains(lower, "ignored") {
		return false
	}
	if strings.Contains(lower, "url selects") || strings.Contains(lower, "exceeds recommended") {
		return false
	}
	validationCaptureMu.Lock()
	defer validationCaptureMu.Unlock()
	if validationCapture == nil {
		return false
	}
	validationCapture.paths[path] = struct{}{}
	return validationCapture.suppress
}

func cloneServerConfig(source *ServerConfig) *ServerConfig {
	if source == nil {
		return DefaultConfig()
	}
	data, err := yaml.Marshal(source)
	if err != nil {
		return DefaultConfig()
	}
	cloned := DefaultConfig()
	if err := yaml.Unmarshal(data, cloned); err != nil {
		return DefaultConfig()
	}
	cloned.Runtime = source.Runtime
	return cloned
}

func configSchemaAtPath(schema reflect.Type, parts []string) reflect.Type {
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if schema == nil || len(parts) == 0 {
		return schema
	}
	switch schema.Kind() {
	case reflect.Struct:
		field, ok := configYAMLField(schema, parts[0])
		if !ok {
			return nil
		}
		return configSchemaAtPath(field.Type, parts[1:])
	case reflect.Map:
		return configSchemaAtPath(schema.Elem(), parts[1:])
	case reflect.Slice, reflect.Array:
		if !strings.HasPrefix(parts[0], configPathIndexPrefix) {
			return nil
		}
		return configSchemaAtPath(schema.Elem(), parts[1:])
	default:
		return nil
	}
}

func serverConfigValueAtPath(cfg *ServerConfig, parts []string) (any, bool) {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, false
	}
	var values map[string]any
	if yaml.Unmarshal(data, &values) != nil {
		return nil, false
	}
	return configValueAtPath(values, parts)
}

func setServerConfigValueAtPath(cfg *ServerConfig, parts []string, value any) bool {
	runtime := cfg.Runtime
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return false
	}
	var values map[string]any
	if yaml.Unmarshal(data, &values) != nil || !setConfigValueAtPath(values, parts, cloneYAMLValue(value)) {
		return false
	}
	data, err = yaml.Marshal(values)
	if err != nil || yaml.Unmarshal(data, cfg) != nil {
		return false
	}
	cfg.Runtime = runtime
	return true
}

func setConfigValueAtPath(root any, parts []string, value any) bool {
	if len(parts) == 0 {
		return false
	}
	if strings.HasPrefix(parts[0], configPathIndexPrefix) {
		items, ok := root.([]any)
		index, err := strconv.Atoi(strings.TrimPrefix(parts[0], configPathIndexPrefix))
		if !ok || err != nil || index < 0 || index >= len(items) {
			return false
		}
		if len(parts) == 1 {
			items[index] = value
			return true
		}
		return setConfigValueAtPath(items[index], parts[1:], value)
	}
	values, ok := root.(map[string]any)
	if !ok {
		return false
	}
	for count := len(parts); count > 0; count-- {
		key := strings.Join(parts[:count], ".")
		child, found := values[key]
		if !found {
			continue
		}
		if count == len(parts) {
			values[key] = value
			return true
		}
		return setConfigValueAtPath(child, parts[count:], value)
	}
	return false
}

func configValidationSources(serverPath string) []string {
	dropins, _ := configDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(serverPath)))
	sources := append([]string{serverPath}, dropins...)
	return append(sources, filepath.Join(filepath.Dir(serverPath), "secrets.yml"))
}

func logConfigValidationWarning(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	paths := validationPathRE.FindAllString(message, -1)
	suppressed := false
	for _, key := range paths {
		suppressed = recordInvalidValidationPath(key, message) || suppressed
	}
	if suppressed {
		return
	}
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
	message := fmt.Sprintf(format, args...)
	if recordInvalidValidationPath(formatConfigPath(pathParts), message) {
		return
	}
	validationSourceMu.RLock()
	sources := append([]string(nil), validationSources...)
	validationSourceMu.RUnlock()
	logConfigValidationWarningAtPathWithSources(pathParts, sources, "%s", message)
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
	if reflect.TypeOf(schema) == reflect.TypeOf(ServerConfig{}) {
		removeUnknownConfigFileKeys(path, schema)
		return
	}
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

func removeUnknownConfigFileKeys(path string, schema any) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil || len(document.Content) == 0 {
		return
	}
	root := document.Content[0]
	unknown := findUnknownConfigKeys(root, reflect.TypeOf(schema), "")
	if len(unknown) == 0 {
		return
	}
	unknownPaths := make(map[string]struct{}, len(unknown))
	for _, key := range unknown {
		unknownPaths[key.path] = struct{}{}
	}
	removeUnknownConfigNodes(root, reflect.TypeOf(schema), "", unknownPaths)
	updated, err := yaml.Marshal(&document)
	if err != nil || bytes.Equal(updated, original) {
		return
	}
	if err := atomicConfigFileReplace(path+".bak", original); err != nil {
		return
	}
	_ = atomicConfigFileReplace(path, updated)
}

func removeUnknownConfigNodes(node *yaml.Node, schema reflect.Type, prefix string, unknown map[string]struct{}) {
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if node == nil || node.Kind != yaml.MappingNode || schema == nil || schema.Kind() != reflect.Struct {
		return
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if keyNode.Kind != yaml.ScalarNode {
			index += 2
			continue
		}
		keyPath := keyNode.Value
		if prefix != "" {
			keyPath = prefix + "." + keyPath
		}
		if _, remove := unknown[keyPath]; remove {
			comments := configNodeComments(keyNode, valueNode)
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			attachConfigComments(node, index, comments)
			continue
		}
		field, exists := configYAMLField(schema, keyNode.Value)
		if !exists && schema == reflect.TypeOf(ServerSettingsConfig{}) && keyNode.Value == "scheduler" {
			removeUnknownSchedulerNodes(valueNode, keyPath, unknown)
		} else if exists {
			removeUnknownConfigNodes(valueNode, field.Type, keyPath, unknown)
		} else if !exists && schema == reflect.TypeOf(SecretServerConfig{}) && keyNode.Value == "notifications" {
			removeUnknownConfigNodes(valueNode, reflect.TypeOf(SecretNotificationsConfig{}), keyPath, unknown)
		}
		index += 2
	}
}

func removeUnknownSchedulerNodes(node *yaml.Node, prefix string, unknown map[string]struct{}) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		path := prefix + "." + keyNode.Value
		if keyNode.Value == "tasks" && valueNode.Kind == yaml.MappingNode {
			for taskIndex := 0; taskIndex+1 < len(valueNode.Content); {
				taskKey, taskValue := valueNode.Content[taskIndex], valueNode.Content[taskIndex+1]
				taskPath := path + "." + taskKey.Value
				if _, remove := unknown[taskPath]; remove {
					comments := configNodeComments(taskKey, taskValue)
					valueNode.Content = append(valueNode.Content[:taskIndex], valueNode.Content[taskIndex+2:]...)
					attachConfigComments(valueNode, taskIndex, comments)
					continue
				}
				removeUnknownConfigNodes(taskValue, reflect.TypeOf(ScheduledTaskConfig{}), taskPath, unknown)
				taskIndex += 2
			}
		} else if _, remove := unknown[path]; remove {
			comments := configNodeComments(keyNode, valueNode)
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			attachConfigComments(node, index, comments)
			continue
		}
		index += 2
	}
}

func configNodeComments(nodes ...*yaml.Node) string {
	var comments []string
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		if node == nil {
			return
		}
		for _, comment := range []string{node.HeadComment, node.LineComment, node.FootComment} {
			if strings.TrimSpace(comment) != "" {
				comments = append(comments, comment)
			}
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	for _, node := range nodes {
		visit(node)
	}
	return strings.Join(comments, "\n")
}

func attachConfigComments(parent *yaml.Node, index int, comments string) {
	if comments == "" {
		return
	}
	if index < len(parent.Content) {
		key := parent.Content[index]
		if key.HeadComment == "" {
			key.HeadComment = comments
		} else {
			key.HeadComment = comments + "\n" + key.HeadComment
		}
		return
	}
	if parent.FootComment == "" {
		parent.FootComment = comments
	} else {
		parent.FootComment += "\n" + comments
	}
}

func atomicConfigFileReplace(path string, data []byte) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".config-cleanup-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		_ = os.Remove(temporaryPath)
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	if directoryHandle, err := os.Open(directory); err == nil {
		_ = directoryHandle.Sync()
		_ = directoryHandle.Close()
	}
	return nil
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
	if strings.HasPrefix(name, "webhooks_") && (schema == reflect.TypeOf(ContactRoleConfig{}) || schema == reflect.TypeOf(SecretContactRoleConfig{})) {
		field, ok := schema.FieldByName("Webhooks")
		return field, ok
	}
	for index := 0; index < schema.NumField(); index++ {
		field := schema.Field(index)
		if field.PkgPath != "" {
			continue
		}
		yamlTag := field.Tag.Get("yaml")
		tagParts := strings.Split(yamlTag, ",")
		tag := tagParts[0]
		if tag == "-" {
			continue
		}
		if len(tagParts) > 1 && tagParts[1] == "inline" {
			if nested, ok := configYAMLField(field.Type, name); ok {
				return nested, true
			}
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
	dropins, err := configDropins(dropinDirectory)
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
		yamlTag := field.Tag.Get("yaml")
		tagParts := strings.Split(yamlTag, ",")
		name := tagParts[0]
		if name == "-" {
			continue
		}
		if len(tagParts) > 1 && tagParts[1] == "inline" {
			normalizeConfigStruct(values, defaults, field.Type, prefix, sources)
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
		if fallback, ok := lowerConfigValue(path, sources, defaultValue, hasDefault, schema, func(candidate any) bool {
			return configValueMatchesType(candidate, schema)
		}); ok {
			return fallback, true
		}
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
		if fallback, ok := lowerConfigValue(path, sources, defaultValue, hasDefault, schema, func(candidate any) bool {
			return configValueMatchesType(candidate, schema)
		}); ok {
			return fallback, true
		}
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

func lowerConfigValue(path string, sources []string, defaultValue any, hasDefault bool, schema reflect.Type, valid func(any) bool) (any, bool) {
	parts := configPathParts(path)
	if len(parts) == 0 || schema == nil {
		return nil, false
	}
	highestSource := -1
	for index, source := range sources {
		if _, _, found := findConfigPathLocation([]string{source}, parts); found {
			highestSource = index
		}
	}
	if highestSource <= 0 || !hasDefault || valid == nil || !valid(defaultValue) {
		return nil, false
	}
	fallback := cloneYAMLValue(defaultValue)
	for _, source := range sources[:highestSource] {
		data, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		layer, err := decodeConfigMap(data, source, false)
		if err != nil {
			continue
		}
		candidate, found := configValueAtPath(layer, parts)
		if !found || candidate == nil || !valid(candidate) {
			continue
		}
		if schema.Kind() == reflect.Map || schema.Kind() == reflect.Struct {
			fallbackMap, fallbackOK := fallback.(map[string]any)
			candidateMap, candidateOK := candidate.(map[string]any)
			if !fallbackOK || !candidateOK {
				continue
			}
			lowerMap := cloneYAMLMap(fallbackMap)
			mergeConfigMap(fallbackMap, candidateMap, lowerMap)
			continue
		}
		fallback = cloneYAMLValue(candidate)
	}
	return fallback, true
}

func lowerValidatedConfigValue(path string, defaultValue any, schema reflect.Type, valid func(any) bool) (any, bool) {
	validationSourceMu.RLock()
	sources := append([]string(nil), validationSources...)
	validationSourceMu.RUnlock()
	return lowerConfigValue(path, sources, defaultValue, true, schema, valid)
}

func configValueAtPath(root any, parts []string) (any, bool) {
	if len(parts) == 0 {
		return root, true
	}
	if strings.HasPrefix(parts[0], configPathIndexPrefix) {
		items, ok := root.([]any)
		index, err := strconv.Atoi(strings.TrimPrefix(parts[0], configPathIndexPrefix))
		if !ok || err != nil || index < 0 || index >= len(items) {
			return nil, false
		}
		return configValueAtPath(items[index], parts[1:])
	}
	values, ok := root.(map[string]any)
	if !ok {
		return nil, false
	}
	for count := len(parts); count > 0; count-- {
		key := strings.Join(parts[:count], ".")
		if value, found := values[key]; found {
			return configValueAtPath(value, parts[count:])
		}
	}
	return nil, false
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
	return findConfigPathLocation(sources, configPathParts(dottedPath))
}

func configPathParts(dottedPath string) []string {
	parts := make([]string, 0, strings.Count(dottedPath, ".")+1)
	for _, match := range validationPathPartRE.FindAllStringSubmatch(dottedPath, -1) {
		parts = append(parts, match[1])
		if match[2] != "" {
			parts = append(parts, configPathIndexPrefix+match[2])
		}
	}
	return parts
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
