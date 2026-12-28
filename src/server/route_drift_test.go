package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/swagger"
	"github.com/go-chi/chi/v5"
)

type routeContract struct {
	method    string
	path      string
	class     string
	optional  bool
	condition string
}

type openAPIRoute struct {
	condition string
}

var (
	contractPathPattern   = regexp.MustCompile("`(/[^`]*)`")
	contractParamPattern  = regexp.MustCompile(`\{[^{}]+\}`)
	apiVersionSegment     = regexp.MustCompile(`^v[0-9]+$`)
	contractAnyMethod     = regexp.MustCompile(`(?i)^\s*ALL\s*$`)
	contractInlineRoute   = regexp.MustCompile("(?i)\\b(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)\\s+(/[^\\s`,;]+)")
)

func TestAIAndIDEARouteContractDrift(t *testing.T) {
	root := projectRoot(t)
	aiText := readProjectFile(t, root, "AI.md")
	ideaText := readProjectFile(t, root, "IDEA.md")

	templateRoutes, prefixes, err := parseTemplateRouteInventory("AI.md", aiText)
	if err != nil {
		t.Fatal(err)
	}
	projectRoutes, hasProjectInventory, err := parseIDEARouteInventory("IDEA.md", ideaText)
	if err != nil {
		t.Fatal(err)
	}
	projectPages, hasPageInventory, err := parseIDEAPageRouteInventory("IDEA.md", ideaText)
	if err != nil {
		t.Fatal(err)
	}
	if !hasProjectInventory {
		t.Fatalf("route inventory drift: IDEA.md is missing the required ### API routes subsection")
	}
	if !hasPageInventory {
		t.Fatalf("route inventory drift: IDEA.md is missing the required ### Page routes subsection")
	}
	contract := mergeRouteContracts(templateRoutes, projectRoutes, projectPages)
	if strings.Contains(aiText, "| `/` | `/api/{api_version}` |") {
		rootAPI := routeContract{method: http.MethodGet, path: canonicalContractPath("/api/{api_version}"), class: "api"}
		contract[routeKey(rootAPI.method, rootAPI.path)] = rootAPI
	}
	if len(contract) == 0 && len(prefixes) == 0 {
		t.Fatal("route inventory drift: no routes were read from AI.md or IDEA.md")
	}

	server, _ := newTestServer(t)
	server.SetDebug(true)
	cfg := server.configSnapshot()
	registered := registeredRouteSet(t, server.Router())
	openAPI := openAPIRouteSet(t)
	pageRegistry := pageRegistryRouteSet(cfg)

	var problems []string
	for _, route := range contract {
		key := routeKey(route.method, route.path)
		if !route.optional && !routeSetContains(registered, key) {
			problems = append(problems, fmt.Sprintf("%s is in the AI.md/IDEA.md inventory but missing from router registration", key))
		}
		switch route.class {
		case "api":
			operation, exists := findOpenAPIRoute(openAPI, key)
			if !exists {
				problems = append(problems, fmt.Sprintf("%s is in the AI.md/IDEA.md API inventory but missing from generated OpenAPI", key))
			} else if route.optional && operation.condition == "" {
				problems = append(problems, fmt.Sprintf("%s is optional but generated OpenAPI has no x-mounted-when condition", key))
			} else if route.condition != "" && !strings.Contains(strings.ToLower(operation.condition), strings.ToLower(strings.TrimSuffix(route.condition, " is true"))) {
				problems = append(problems, fmt.Sprintf("%s generated OpenAPI x-mounted-when condition %q does not match %q", key, operation.condition, route.condition))
			}
		case "page":
			if _, exists := findOpenAPIRoute(openAPI, key); exists {
				problems = append(problems, fmt.Sprintf("%s is a PAGE route and must not appear in generated OpenAPI", key))
			}
			if routeSetContains(registered, key) && (route.method == http.MethodGet || route.method == http.MethodHead) && !isActionRoute(route) && !pageRegistry[route.path] {
				problems = append(problems, fmt.Sprintf("%s is a PAGE route but missing from serverPageRouteRegistry", route.path))
			}
		case "internal":
			if _, exists := findOpenAPIRoute(openAPI, key); exists {
				problems = append(problems, fmt.Sprintf("%s is INTERNAL and must not appear in generated OpenAPI", key))
			}
		}
	}

	contractPaths := make(map[string]bool, len(contract))
	for _, route := range contract {
		contractPaths[route.path] = true
	}
	for key := range registered {
		if _, exists := contract[key]; exists || isTextRepresentationAlias(key, contract) || coveredByContractPrefix(key, prefixes) {
			continue
		}
		if isImplicitHeadRoute(key, registered) {
			continue
		}
		path := routePath(key)
		if strings.HasPrefix(path, "/api/") || path == "/healthz" || path == "/mcp" || contractPaths[path] {
			problems = append(problems, fmt.Sprintf("%s is registered in the router but absent from AI.md/IDEA.md inventories", key))
		}
	}
	for key := range openAPI {
		if _, exists := contract[key]; !exists && !isTextRepresentationAlias(key, contract) {
			problems = append(problems, fmt.Sprintf("%s is in generated OpenAPI but absent from AI.md/IDEA.md inventories", key))
		}
	}
	for _, prefix := range prefixes {
		count := 0
		for key := range registered {
			if routePath(key) == prefix.path || strings.HasPrefix(routePath(key), strings.TrimSuffix(prefix.path, "*")) {
				if isImplicitHeadRoute(key, registered) {
					continue
				}
				count++
				if _, declared := contract[key]; !declared && !isTextRepresentationAlias(key, contract) {
					problems = append(problems, fmt.Sprintf("%s is registered under prefix %s but has no explicit inventory row", key, prefix.path))
				}
			}
		}
		if count == 0 {
			problems = append(problems, fmt.Sprintf("prefix %s has no registered routes", prefix.path))
		}
	}
	for path := range pageRegistry {
		if !routeSetContains(registered, routeKey(http.MethodGet, path)) {
			problems = append(problems, fmt.Sprintf("%s is in serverPageRouteRegistry but missing GET router registration", path))
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		if len(problems) > 100 {
			problems = append(problems[:100], fmt.Sprintf("... and %d additional route mismatches", len(problems)-100))
		}
		t.Fatalf("route inventory drift (%d mismatch(es)):\n- %s", len(problems), strings.Join(problems, "\n- "))
	}
}

func TestRouteInventoryParsersRejectMalformedRows(t *testing.T) {
	tests := []struct {
		name   string
		source string
		input  string
		line   string
		parse  func(string, string) error
	}{
		{
			name: "template multiple paths", source: "AI.md", line: ":3:",
			input: "| Path | Method |\n| --- | --- |\n| `/one` and `/two` | GET |\n",
			parse: func(source, input string) error { _, _, err := parseTemplateRouteInventory(source, input); return err },
		},
		{
			name: "template invalid mixed method", source: "AI.md", line: ":3:",
			input: "| Path | Method |\n| --- | --- |\n| `/one` | GET/nope |\n",
			parse: func(source, input string) error { _, _, err := parseTemplateRouteInventory(source, input); return err },
		},
		{
			name: "template short row", source: "AI.md", line: ":3:",
			input: "| Path | Method |\n| --- | --- |\n| `/one` |\n",
			parse: func(source, input string) error { _, _, err := parseTemplateRouteInventory(source, input); return err },
		},
		{
			name: "project invalid mixed method", source: "IDEA.md", line: ":4:",
			input: "### API routes\n| Path | Method |\n| --- | --- |\n| `/api/one` | GET/nope |\n",
			parse: func(source, input string) error { _, _, err := parseIDEARouteInventory(source, input); return err },
		},
		{
			name: "project page empty method", source: "IDEA.md", line: ":4:",
			input: "### Page routes\n| Path | Method |\n| --- | --- |\n| `/page` |  |\n",
			parse: func(source, input string) error { _, _, err := parseIDEAPageRouteInventory(source, input); return err },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.parse(test.source, test.input)
			if err == nil {
				t.Fatal("malformed inventory row was accepted")
			}
			message := err.Error()
			for _, expected := range []string{test.source, test.line, "cell"} {
				if !strings.Contains(message, expected) {
					t.Fatalf("parser error %q does not identify %q", message, expected)
				}
			}
		})
	}
}

func projectRoot(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("route inventory drift: cannot locate test source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(source), "..", ".."))
}

func readProjectFile(t *testing.T, root, name string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatalf("route inventory drift: read %s: %v", name, err)
	}
	return string(contents)
}

func parseTemplateRouteInventory(source, markdown string) (map[string]routeContract, []routeContract, error) {
	routes := make(map[string]routeContract)
	var prefixes []routeContract
	lines := strings.Split(markdown, "\n")
	var heading string
	fenced := false
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			heading = strings.TrimLeft(trimmed, "# ")
		}
		if !strings.HasPrefix(trimmed, "|") || i+1 >= len(lines) || !isMarkdownSeparator(lines[i+1]) {
			continue
		}
		header := splitMarkdownRow(lines[i])
		pathColumn, methodColumn := inventoryColumns(header)
		if pathColumn < 0 || methodColumn < 0 {
			continue
		}
		illustrative := isIllustrativeTable(lines, i)
		optionalSection := strings.Contains(strings.ToUpper(heading), "OPTIONAL")
		for i += 2; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
			cells := splitMarkdownRow(lines[i])
			if illustrative {
				continue
			}
			pathCell, ok := inventoryCell(source, i+1, cells, pathColumn, "path")
			if !ok {
				return nil, nil, inventoryCellError(source, i+1, "path", "<missing>", "column is missing")
			}
			path, err := parseInventoryPath(source, i+1, pathCell)
			if err != nil {
				return nil, nil, err
			}
			methodCell, ok := inventoryCell(source, i+1, cells, methodColumn, "method")
			if !ok {
				return nil, nil, inventoryCellError(source, i+1, "method", "<missing>", "column is missing")
			}
			if contractAnyMethod.MatchString(methodCell) {
				if !strings.HasSuffix(path, "/*") {
					return nil, nil, inventoryCellError(source, i+1, "method", methodCell, "ALL is valid only for a prefix path ending in /*")
				}
				for _, expanded := range expandOptionalPath(path) {
					if strings.HasSuffix(expanded, "/*") {
						prefixes = append(prefixes, routeContract{method: "ALL", path: canonicalContractPath(expanded), optional: optionalSection})
					}
				}
				continue
			}
			methods, err := parseInventoryMethods(source, i+1, methodCell, false)
			if err != nil {
				return nil, nil, err
			}
			for _, expanded := range expandOptionalPath(path) {
				for _, method := range methods {
					condition := rowMountCondition(cells)
					optional := optionalSection || condition != ""
					route := routeContract{method: method, path: canonicalContractPath(expanded), class: contractRouteClass(expanded), optional: optional, condition: condition}
					routes[routeKey(route.method, route.path)] = route
				}
			}
		}
	}
	return routes, prefixes, nil
}

func parseIDEARouteInventory(source, markdown string) (map[string]routeContract, bool, error) {
	routes := make(map[string]routeContract)
	lines := strings.Split(markdown, "\n")
	inInventory := false
	seen := false
	pathColumn, methodColumn := -1, -1
	for index, line := range lines {
		lineNumber := index + 1
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			inInventory = strings.TrimSpace(strings.TrimPrefix(trimmed, "### ")) == "API routes"
			if inInventory {
				seen = true
				pathColumn, methodColumn = -1, -1
			}
			continue
		}
		if !inInventory {
			continue
		}
		if strings.HasPrefix(trimmed, "|") {
			if isMarkdownSeparator(trimmed) {
				continue
			}
			cells := splitMarkdownRow(trimmed)
			if pathColumn < 0 || methodColumn < 0 {
				pathColumn, methodColumn = inventoryColumns(cells)
				if pathColumn < 0 || methodColumn < 0 {
					return nil, seen, inventoryCellError(source, lineNumber, "header", trimmed, "API route table requires path and method columns")
				}
				continue
			}
			pathCell, ok := inventoryCell(source, lineNumber, cells, pathColumn, "path")
			if !ok {
				return nil, seen, inventoryCellError(source, lineNumber, "path", "<missing>", "column is missing")
			}
			path, err := parseInventoryPath(source, lineNumber, pathCell)
			if err != nil {
				return nil, seen, err
			}
			methodCell, ok := inventoryCell(source, lineNumber, cells, methodColumn, "method")
			if !ok {
				return nil, seen, inventoryCellError(source, lineNumber, "method", "<missing>", "column is missing")
			}
			methods, err := parseInventoryMethods(source, lineNumber, methodCell, true)
			if err != nil {
				return nil, seen, err
			}
			path = canonicalContractPath(path)
			for _, method := range methods {
				routes[routeKey(method, path)] = routeContract{method: method, path: path, class: contractRouteClass(path)}
			}
			continue
		}
		inline := contractInlineRoute.FindAllStringSubmatch(line, -1)
		for _, match := range inline {
			method := strings.ToUpper(match[1])
			path := canonicalContractPath(match[2])
			routes[routeKey(method, path)] = routeContract{method: method, path: path, class: contractRouteClass(path)}
		}
	}
	return routes, seen, nil
}

func parseIDEAPageRouteInventory(source, markdown string) (map[string]routeContract, bool, error) {
	routes := make(map[string]routeContract)
	lines := strings.Split(markdown, "\n")
	inInventory := false
	seen := false
	pathColumn, methodColumn := -1, -1
	for index, line := range lines {
		lineNumber := index + 1
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			inInventory = strings.TrimSpace(strings.TrimPrefix(trimmed, "### ")) == "Page routes"
			if inInventory {
				seen = true
				pathColumn, methodColumn = -1, -1
			}
			continue
		}
		if !inInventory || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := splitMarkdownRow(trimmed)
		if isMarkdownSeparator(trimmed) {
			continue
		}
		if pathColumn < 0 || methodColumn < 0 {
			pathColumn, methodColumn = inventoryColumns(cells)
			if pathColumn < 0 || methodColumn < 0 {
				return nil, seen, inventoryCellError(source, lineNumber, "header", trimmed, "page route table requires path and method columns")
			}
			continue
		}
		pathCell, ok := inventoryCell(source, lineNumber, cells, pathColumn, "path")
		if !ok {
			return nil, seen, inventoryCellError(source, lineNumber, "path", "<missing>", "column is missing")
		}
		path, err := parseInventoryPath(source, lineNumber, pathCell)
		if err != nil {
			return nil, seen, err
		}
		methodCell, ok := inventoryCell(source, lineNumber, cells, methodColumn, "method")
		if !ok {
			return nil, seen, inventoryCellError(source, lineNumber, "method", "<missing>", "column is missing")
		}
		methods, err := parseInventoryMethods(source, lineNumber, methodCell, false)
		if err != nil {
			return nil, seen, err
		}
		path = canonicalContractPath(path)
		for _, method := range methods {
			routes[routeKey(method, path)] = routeContract{method: method, path: path, class: "page"}
		}
	}
	return routes, seen, nil
}

func splitMarkdownRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	return strings.Split(trimmed, "|")
}

func isMarkdownSeparator(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "|") {
		return false
	}
	return strings.Contains(trimmed, "---")
}

func inventoryColumns(header []string) (int, int) {
	pathColumn, methodColumn := -1, -1
	for index, cell := range header {
		name := strings.ToLower(strings.TrimSpace(cell))
		name = strings.Trim(name, "`* ")
		if name == "endpoint" || name == "path" || name == "route" {
			pathColumn = index
		}
		if name == "method" || name == "methods" {
			methodColumn = index
		}
	}
	return pathColumn, methodColumn
}

func inventoryCell(source string, line int, cells []string, column int, name string) (string, bool) {
	if column < 0 || column >= len(cells) {
		return "", false
	}
	return strings.TrimSpace(cells[column]), true
}

func parseInventoryPath(source string, line int, cell string) (string, error) {
	trimmed := strings.TrimSpace(cell)
	matches := contractPathPattern.FindAllStringSubmatch(trimmed, -1)
	if len(matches) != 1 || trimmed != "`"+matches[0][1]+"`" {
		return "", inventoryCellError(source, line, "path", cell, "must contain exactly one backticked path and nothing else")
	}
	path := matches[0][1]
	if !strings.HasPrefix(path, "/") {
		return "", inventoryCellError(source, line, "path", cell, "must start with /")
	}
	return strings.SplitN(path, "?", 2)[0], nil
}

func parseInventoryMethods(source string, line int, cell string, allowProtocolMethods bool) ([]string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(cell, "`", ""))
	if value == "" {
		return nil, inventoryCellError(source, line, "method", cell, "must list at least one method")
	}
	parts := regexp.MustCompile(`[/,]`).Split(value, -1)
	methods := make([]string, 0, len(parts))
	for _, part := range parts {
		method := strings.TrimSpace(part)
		if method == "" || method != strings.ToUpper(method) {
			return nil, inventoryCellError(source, line, "method", cell, "contains an empty or non-uppercase method")
		}
		valid := false
		if allowProtocolMethods {
			valid = regexp.MustCompile(`^[A-Z]+$`).MatchString(method)
		} else {
			switch method {
			case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				valid = true
			}
		}
		if !valid {
			return nil, inventoryCellError(source, line, "method", cell, "contains a method outside the allowed route method set")
		}
		methods = append(methods, method)
	}
	return methods, nil
}

func inventoryCellError(source string, line int, cellName, cell, reason string) error {
	return fmt.Errorf("%s:%d: malformed %s cell %q: %s", source, line, cellName, cell, reason)
}

func expandOptionalPath(path string) []string {
	start := strings.IndexByte(path, '[')
	if start < 0 {
		return []string{path}
	}
	end := strings.IndexByte(path[start:], ']')
	if end < 0 {
		return []string{path}
	}
	end += start
	without := expandOptionalPath(path[:start] + path[end+1:])
	with := expandOptionalPath(path[:start] + path[start+1:end] + path[end+1:])
	return append(without, with...)
}

func canonicalContractPath(path string) string {
	path = strings.TrimSpace(path)
	path = strings.SplitN(path, "?", 2)[0]
	if path != "/" && strings.HasSuffix(path, "/") {
		path = strings.TrimSuffix(path, "/")
	}
	path = strings.ReplaceAll(path, "{api_version}", "{apiVersion}")
	path = contractParamPattern.ReplaceAllStringFunc(path, func(parameter string) string {
		if parameter == "{apiVersion}" {
			return parameter
		}
		return "{}"
	})
	return path
}

func contractRouteClass(path string) string {
	if isInternalContractPath(path) {
		return "internal"
	}
	if strings.HasPrefix(path, "/api/") || path == "/mcp" {
		return "api"
	}
	return "page"
}

func isInternalContractPath(path string) bool {
	return strings.HasPrefix(path, "/debug/") || strings.HasPrefix(path, "/metrics") || strings.HasPrefix(path, "/api/metrics") || strings.Contains(path, "/server/metrics") || strings.Contains(path, "/api/metrics") || strings.HasPrefix(path, "/server/tor/") || strings.HasPrefix(path, "/internal/")
}

func isIllustrativeTable(lines []string, tableHeader int) bool {
	for index := tableHeader - 1; index >= 0; index-- {
		line := strings.TrimSpace(lines[index])
		if line == "" {
			break
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "illustrative") || strings.Contains(lower, "for example") || strings.HasPrefix(lower, "example") || strings.Contains(lower, "example:") {
			return true
		}
	}
	return false
}

func rowMountCondition(cells []string) string {
	joined := strings.Join(cells, " ")
	conditionPattern := regexp.MustCompile(`(?i)(server\.[a-z0-9_.-]+(?:\.enabled)?\s*(?:is\s+true|=\s*true))`)
	if match := conditionPattern.FindString(joined); match != "" {
		return strings.TrimSpace(match)
	}
	return ""
}

func isActionRoute(route routeContract) bool {
	return route.path == "/server/preferences/sync/import" || route.method == http.MethodPost && strings.HasPrefix(route.path, "/server/preferences/")
}

func mergeRouteContracts(groups ...map[string]routeContract) map[string]routeContract {
	merged := make(map[string]routeContract)
	for _, group := range groups {
		for key, route := range group {
			if previous, exists := merged[key]; exists {
				route.optional = route.optional && previous.optional
				if route.condition == "" {
					route.condition = previous.condition
				}
			}
			merged[key] = route
		}
	}
	return merged
}

func routeKey(method, path string) string {
	return strings.ToUpper(strings.TrimSpace(method)) + " " + canonicalContractPath(path)
}

func routePath(key string) string {
	_, path, _ := strings.Cut(key, " ")
	return path
}

func routeSetContains(routes map[string]bool, required string) bool {
	for registered := range routes {
		if routesMatch(registered, required) {
			return true
		}
	}
	return false
}

func findOpenAPIRoute(routes map[string]openAPIRoute, required string) (openAPIRoute, bool) {
	for registered, operation := range routes {
		if routesMatch(registered, required) {
			return operation, true
		}
	}
	return openAPIRoute{}, false
}

func routesMatch(left, right string) bool {
	leftMethod, leftPath, leftOK := strings.Cut(left, " ")
	rightMethod, rightPath, rightOK := strings.Cut(right, " ")
	if !leftOK || !rightOK || leftMethod != rightMethod {
		return false
	}
	leftSegments := strings.Split(leftPath, "/")
	rightSegments := strings.Split(rightPath, "/")
	if len(leftSegments) != len(rightSegments) {
		return false
	}
	for index, leftSegment := range leftSegments {
		rightSegment := rightSegments[index]
		if leftSegment == "{apiVersion}" && (rightSegment == "{apiVersion}" || apiVersionSegment.MatchString(rightSegment)) {
			continue
		}
		if rightSegment == "{apiVersion}" && apiVersionSegment.MatchString(leftSegment) {
			continue
		}
		if leftSegment != "{}" && rightSegment != "{}" && leftSegment != rightSegment {
			return false
		}
	}
	return true
}

func registeredRouteSet(t *testing.T, router chi.Routes) map[string]bool {
	t.Helper()
	registered := make(map[string]bool)
	err := chi.Walk(router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		path = canonicalContractPath(path)
		if method == "*" {
			registered[routeKey("*", path)] = true
			return nil
		}
		registered[routeKey(method, path)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("route inventory drift: walk router: %v", err)
	}
	return registered
}

func openAPIRouteSet(t *testing.T) map[string]openAPIRoute {
	t.Helper()
	contents, err := swagger.EmbeddedSpec()
	if err != nil {
		t.Fatalf("route inventory drift: read embedded OpenAPI superset: %v", err)
	}
	var spec struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(contents, &spec); err != nil {
		t.Fatalf("route inventory drift: parse generated OpenAPI: %v", err)
	}
	base := "/api/{apiVersion}"
	if len(spec.Servers) > 0 {
		if parsed, err := url.Parse(spec.Servers[0].URL); err == nil && parsed.Path != "" {
			base = canonicalContractPath(parsed.Path)
			base = regexp.MustCompile(`/v[0-9]+$`).ReplaceAllString(base, "/{apiVersion}")
		}
	}
	routes := make(map[string]openAPIRoute)
	for path, operations := range spec.Paths {
		for method, raw := range operations {
			method = strings.ToUpper(method)
			if !isContractMethod(method) {
				continue
			}
			var operation struct {
				MountedWhen string `json:"x-mounted-when"`
				Servers     []struct {
					URL string `json:"url"`
				} `json:"servers"`
			}
			if err := json.Unmarshal(raw, &operation); err != nil {
				t.Fatalf("route inventory drift: parse OpenAPI operation %s %s: %v", method, path, err)
			}
			operationBase := base
			if len(operation.Servers) > 0 {
				if parsed, err := url.Parse(operation.Servers[0].URL); err == nil {
					operationBase = canonicalContractPath(parsed.Path)
					if operationBase == "/" {
						operationBase = ""
					}
				}
			}
			full := operationBase + path
			if path == "/" {
				full = operationBase + "/"
			}
			routes[routeKey(method, full)] = openAPIRoute{condition: operation.MountedWhen}
		}
	}
	return routes
}

func isImplicitHeadRoute(key string, registered map[string]bool) bool {
	return strings.HasPrefix(key, http.MethodHead+" ") &&
		routeSetContains(registered, routeKey(http.MethodGet, routePath(key)))
}

func isContractMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
		return true
	default:
		return false
	}
}

func pageRegistryRouteSet(cfg *config.ServerConfig) map[string]bool {
	paths := make(map[string]bool)
	for _, path := range serverPageRouteRegistry {
		paths[canonicalContractPath(path)] = true
	}
	_ = cfg
	return paths
}

func coveredByContractPrefix(key string, prefixes []routeContract) bool {
	path := routePath(key)
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, strings.TrimSuffix(prefix.path, "*")) {
			return true
		}
	}
	return false
}

func isTextRepresentationAlias(key string, contract map[string]routeContract) bool {
	parts := strings.SplitN(key, " ", 2)
	if len(parts) != 2 || !strings.HasSuffix(parts[1], ".txt") {
		return false
	}
	base := strings.TrimSuffix(parts[1], ".txt")
	_, exists := contract[routeKey(parts[0], base)]
	return exists
}
