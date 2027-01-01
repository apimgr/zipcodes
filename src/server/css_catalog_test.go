package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

var cssClassName = regexp.MustCompile(`\.([a-z][a-z0-9_-]*)`)
var cssCatalogUtility = regexp.MustCompile(`\.([a-z][a-z0-9_-]*)-\{([0-9,]+)\}`)
var copyButtonMarkup = regexp.MustCompile(`(?s)<button\b[^>]*class="[^"]*\bcopy-btn\b[^"]*"[^>]*>`)
var forbiddenJavaScriptSink = regexp.MustCompile(`(?i)\b(?:innerHTML|insertAdjacentHTML|document\s*\.\s*write|eval\s*\(|new\s+Function\s*\()`)

func dynamicClassDiagnostic(locations []string, fallbackLocation, message string) string {
	if len(locations) == 0 {
		return fallbackLocation + " [dynamic-template-class] " + message
	}
	return strings.Join(locations, ", ") + " [dynamic-template-class] " + message
}

func cssCatalogParseError(name string, source []byte, offset int, err error) error {
	return fmt.Errorf("%s:%d [css-parse] CSS parse error: %w", name, sourceLine(source, offset), err)
}

func cssParserErrorDiagnostic(name string, source []byte, parser *css.Parser) error {
	err := parser.Err()
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return cssCatalogParseError(name, source, parser.Offset(), err)
}

func javascriptSinkDiagnostic(name string, source []byte) (string, bool) {
	match := forbiddenJavaScriptSink.Find(source)
	if match == nil {
		return "", false
	}
	offset := bytes.Index(source, match)
	return fmt.Sprintf("%s:%d [javascript-markup-sink] uses forbidden markup sink %q", name, sourceLine(source, offset), match), true
}

func sourceFragmentDiagnostic(name string, source []byte, fragment, rule, message string) string {
	offset := bytes.Index(source, []byte(fragment))
	if offset < 0 {
		offset = 0
	}
	return fmt.Sprintf("%s:%d [%s] %s", name, sourceLine(source, offset), rule, message)
}

func TestCSSCatalogParseErrorsIncludeSourceLocation(t *testing.T) {
	source := []byte(".valid { color: red; }\n\x00")
	parser := css.NewParser(parse.NewInput(bytes.NewReader(source)), false)
	for {
		grammar, _, _ := parser.Next()
		if grammar != css.ErrorGrammar {
			continue
		}
		diagnostic := cssParserErrorDiagnostic("static/css/components.css", source, parser)
		if diagnostic == nil || !strings.HasPrefix(diagnostic.Error(), "static/css/components.css:2 [css-parse] CSS parse error:") {
			t.Fatalf("CSS parser diagnostic = %v, want actual parser error with file, line, and rule", diagnostic)
		}
		return
	}
}

func TestCSSCatalogRejectsUnusedComponentAndProjectProperties(t *testing.T) {
	definitions := map[string][]string{
		"--component-card-width": {"static/css/common.css:10"},
		"--component-card-gap":   {"static/css/common.css:11"},
		"--project-result-width": {"static/css/public.css:12"},
		"--color-text":           {"static/css/common.css:13"},
	}
	references := map[string]bool{"--component-card-gap": true, "--color-text": true}
	projectProperties := map[string]bool{"--project-result-width": true}
	unused := unusedCSSComponentProperties(definitions, references, projectProperties)
	if len(unused) != 2 || len(unused["--component-card-width"]) != 1 || len(unused["--project-result-width"]) != 1 {
		t.Fatalf("unused component/project properties = %#v", unused)
	}
}

func TestCSSCustomPropertyInventoryIgnoresComments(t *testing.T) {
	source := []byte(":root {\n  --component-real-gap: 1rem;\n  /* var(--component-real-gap) */\n}\n/* --project-comment-only: 2rem; */\n")
	withoutComments := stripCSSComments(source)
	definitions := regexp.MustCompile(`(--[a-z][a-z0-9-]*)\s*:`).FindAllStringSubmatch(string(withoutComments), -1)
	references := regexp.MustCompile(`(?i)var\(\s*(--[a-z][a-z0-9-]*)\b`).FindAllStringSubmatch(string(withoutComments), -1)
	if len(definitions) != 1 || definitions[0][1] != "--component-real-gap" {
		t.Fatalf("CSS definitions after comment removal = %#v", definitions)
	}
	if len(references) != 0 {
		t.Fatalf("CSS references after comment removal = %#v", references)
	}
	unused := unusedCSSComponentProperties(
		map[string][]string{"--component-real-gap": {"static/css/common.css:2"}},
		map[string]bool{},
		map[string]bool{},
	)
	if len(unused) != 1 {
		t.Fatalf("comment-only reference hid unused component property: %#v", unused)
	}
}

func stripCSSComments(source []byte) []byte {
	clean := bytes.Clone(source)
	quote := byte(0)
	escaped := false
	for index := 0; index < len(clean); index++ {
		current := clean[index]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if current == '\\' {
				escaped = true
				continue
			}
			if current == quote {
				quote = 0
			}
			continue
		}
		if current == '\'' || current == '"' {
			quote = current
			continue
		}
		if current != '/' || index+1 >= len(clean) || clean[index+1] != '*' {
			continue
		}
		clean[index] = ' '
		clean[index+1] = ' '
		index += 2
		for index < len(clean) {
			if clean[index] == '*' && index+1 < len(clean) && clean[index+1] == '/' {
				clean[index] = ' '
				clean[index+1] = ' '
				index++
				break
			}
			if clean[index] != '\n' && clean[index] != '\r' {
				clean[index] = ' '
			}
			index++
		}
	}
	return clean
}

func TestDynamicClassDiagnosticIncludesSourceLocation(t *testing.T) {
	diagnostic := dynamicClassDiagnostic([]string{"template/page/public.tmpl:18"}, "src/server/css_catalog_test.go:42", "no project stylesheet rule styles dynamic class .feature-enabled")
	if !strings.HasPrefix(diagnostic, "template/page/public.tmpl:18 [dynamic-template-class]") {
		t.Fatalf("dynamic class diagnostic = %q, want a file, source line, and rule", diagnostic)
	}
	missingLocation := dynamicClassDiagnostic(nil, "src/server/css_catalog_test.go:42", "dynamic class .untracked has no source location inventory")
	if !strings.HasPrefix(missingLocation, "src/server/css_catalog_test.go:42 [dynamic-template-class]") {
		t.Fatalf("missing-location diagnostic = %q, want a file, source line, and rule", missingLocation)
	}
}

func TestJavaScriptSinkDiagnosticsIncludeSourceLineAndRule(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{name: "innerHTML", source: `node.innerHTML = value;`},
		{name: "insertAdjacentHTML", source: `node.insertAdjacentHTML("beforeend", value);`},
		{name: "document.write", source: `document.write(value);`},
		{name: "eval", source: `eval(value);`},
		{name: "new Function", source: `new Function(value);`},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := []byte("const safe = true;\n" + test.source + "\n")
			diagnostic, found := javascriptSinkDiagnostic("static/js/pages/example.js", source)
			if !found || !strings.HasPrefix(diagnostic, "static/js/pages/example.js:2 [javascript-markup-sink]") {
				t.Fatalf("JavaScript sink diagnostic = %q, found=%t, want file:line and rule", diagnostic, found)
			}
		})
	}
}

func sourceLine(source []byte, offset int) int {
	if offset < 0 {
		return 1
	}
	if offset > len(source) {
		offset = len(source)
	}
	return bytes.Count(source[:offset], []byte("\n")) + 1
}

func cssSourceLocation(name string, source []byte, fragment string) string {
	offset := bytes.Index(source, []byte(fragment))
	if offset < 0 {
		return fmt.Sprintf("%s:1", name)
	}
	return fmt.Sprintf("%s:%d", name, sourceLine(source, offset))
}

func cssSourceDiagnostic(name string, source []byte, fragment, rule, message string) string {
	return fmt.Sprintf("%s [%s] %s", cssSourceLocation(name, source, fragment), rule, message)
}

func TestCSSSourceLocationReportsMatchedLineAndMissingRule(t *testing.T) {
	source := []byte(".first { color: red; }\n.second { color: blue; }\n")
	if got := cssSourceLocation("static/css/components.css", source, ".second {"); got != "static/css/components.css:2" {
		t.Fatalf("matched CSS location = %q, want line 2", got)
	}
	if got := cssSourceLocation("static/css/components.css", source, ".missing {"); got != "static/css/components.css:1" {
		t.Fatalf("missing CSS location = %q", got)
	}
	if got := cssSourceDiagnostic("static/css/components.css", source, ".missing {", "required-component-rule", "missing required rule"); got != "static/css/components.css:1 [required-component-rule] missing required rule" {
		t.Fatalf("missing CSS rule diagnostic = %q", got)
	}
}

func TestCopyButtonsUseTranslatedFeedbackState(t *testing.T) {
	appJS, err := staticFiles.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(appJS), "classList.add('is-copied')") || !strings.Contains(string(appJS), "classList.remove('is-copied')") {
		t.Fatal(sourceFragmentDiagnostic("static/js/app.js", appJS, "classList.add('is-copied')", "copy-feedback-state", "copy feedback JavaScript does not toggle the is-copied state"))
	}
	if !strings.Contains(string(appJS), "closest('[data-js-copy]')") || strings.Contains(string(appJS), "closest('[data-copy]')") {
		t.Fatal(sourceFragmentDiagnostic("static/js/app.js", appJS, "closest('[data-js-copy]')", "copy-feedback-hook", "copy feedback JavaScript does not use the specified data-js-copy hook"))
	}
	if strings.Contains(string(appJS), "classList.add('copied')") || strings.Contains(string(appJS), "classList.remove('copied')") {
		t.Fatal(sourceFragmentDiagnostic("static/js/app.js", appJS, "classList.add('copied')", "copy-feedback-state", "copy feedback JavaScript still uses the obsolete copied state"))
	}
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(styles), ".copy-btn.is-copied") || strings.Contains(string(styles), ".copy-btn.copied") {
		t.Fatal(sourceFragmentDiagnostic("static/css/components.css", styles, ".copy-btn.is-copied", "copy-feedback-state", "copy feedback stylesheet does not match the is-copied state"))
	}
	buttons := 0
	err = fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".tmpl" {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, match := range copyButtonMarkup.FindAllIndex(data, -1) {
			buttons++
			button := data[match[0]:match[1]]
			if !bytes.Contains(button, []byte(`data-js-copy`)) || !bytes.Contains(button, []byte(`data-copied-label="{{t `)) || !bytes.Contains(button, []byte(`"common.copied"`)) || !bytes.Contains(button, []byte(`aria-live="polite"`)) {
				return fmt.Errorf("%s:%d [copy-button-feedback] embedded template has a copy button without its translated, announced success label", name, sourceLine(data, match[0]))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if buttons == 0 {
		t.Fatal("template/page/tokens_manage.tmpl:1 [copy-button-presence] no copy buttons were found in embedded templates")
	}
}

func TestCredentialCopyControlsUseVisibleText(t *testing.T) {
	template, err := webTemplateFiles.ReadFile("template/page/tokens_manage.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{`.PrimaryRaw`, `.Raw`} {
		fragment := `data-copy="{{` + credential + `}}"`
		if bytes.Contains(template, []byte(fragment)) {
			t.Errorf("%s", sourceFragmentDiagnostic("template/page/tokens_manage.tmpl", template, fragment, "credential-copy-source", fmt.Sprintf("credential %s is embedded in a copy-control attribute", credential)))
		}
	}
	appJS, err := staticFiles.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(appJS, []byte("button.closest('.copy-value')?.querySelector('code')?.textContent")) {
		t.Fatal(sourceFragmentDiagnostic("static/js/app.js", appJS, "button.closest('.copy-value')?.querySelector('code')?.textContent", "credential-copy-source", "copy handler does not read the paired visible credential value"))
	}
}

func TestProjectJavaScriptAvoidsMarkupInjectionSinks(t *testing.T) {
	if err := fs.WalkDir(staticFiles, "static/js", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".js" {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		if diagnostic, found := javascriptSinkDiagnostic(name, data); found {
			return errors.New(diagnostic)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestJavaScriptSinkDiagnosticIncludesSourceLine(t *testing.T) {
	source := []byte("const safe = true;\nnode.innerHTML = value;\n")
	diagnostic, found := javascriptSinkDiagnostic("static/js/app.js", source)
	if !found || !strings.HasPrefix(diagnostic, "static/js/app.js:2 [javascript-markup-sink]") {
		t.Fatalf("JavaScript sink diagnostic = %q, found=%t, want file:line and rule", diagnostic, found)
	}
}

func TestProjectJavaScriptFilesStayWithinDocumentedBudgets(t *testing.T) {
	if err := fs.WalkDir(staticFiles, "static/js", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".js" {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		limit := 0
		sharedLimit := 0
		switch name {
		case "static/js/app.js":
			limit = 1500
			sharedLimit = 600
		case "static/js/sw.js":
			limit = 1500
		default:
			if strings.HasPrefix(name, "static/js/pages/") || strings.HasPrefix(name, "static/js/components/") {
				limit = 300
				if strings.Count(strings.TrimPrefix(name, "static/js/"), "/") != 1 {
					return fmt.Errorf("%s:1 [javascript-file-location] is nested below the one-level scoped JavaScript directory", name)
				}
			} else {
				return fmt.Errorf("%s:1 [javascript-file-allowlist] is outside the JavaScript files allowed by AI.md", name)
			}
		}
		if limit == 0 {
			return fmt.Errorf("%s:1 [javascript-budget] has no documented file budget", name)
		}
		lines := javascriptCodeLineCount(string(data))
		if lines > limit {
			return fmt.Errorf("%s:%d [javascript-budget] exceeds AI.md's file budget: %d non-blank, non-comment lines, maximum %d", name, javascriptCodeLineAtCount(string(data), limit+1), lines, limit)
		}
		if sharedLimit > 0 && lines > sharedLimit {
			features, err := javascriptProjectFeatureSections(string(data))
			if err != nil {
				return fmt.Errorf("%s:%d [javascript-feature-markers] %w", name, javascriptProjectFeatureErrorLine(err), err)
			}
			idea, err := os.ReadFile(filepath.Join(projectRoot(t), "IDEA.md"))
			if err != nil {
				return err
			}
			sharedLines := lines
			for feature, section := range features {
				featureLines := javascriptCodeLineCount(section)
				featureLine := javascriptProjectFeatureLine(string(data), feature)
				sharedLines -= featureLines
				if featureLines == 0 {
					t.Errorf("%s:%d [javascript-feature-budget] project feature %q contains no JavaScript", name, featureLine, feature)
				}
				if !strings.Contains(string(idea), feature) || !strings.Contains(string(idea), "`static/js/app.js`") {
					t.Errorf("%s:%d [javascript-feature-inventory] project feature %q has no matching IDEA.md JavaScript feature row", name, featureLine, feature)
				}
			}
			if sharedLines <= sharedLimit {
				return nil
			}
			return fmt.Errorf("%s:%d [javascript-shared-budget] exceeds AI.md's shared app.js budget: %d shared-feature lines, maximum %d", name, javascriptCodeLineAtCount(string(data), sharedLimit+1), sharedLines, sharedLimit)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func javascriptProjectFeatureLine(source, feature string) int {
	wanted := "// Project feature: " + feature
	for lineNumber, line := range strings.Split(source, "\n") {
		if strings.TrimSpace(line) == wanted {
			return lineNumber + 1
		}
	}
	return 1
}

func javascriptProjectFeatureErrorLine(err error) int {
	if err == nil {
		return 1
	}
	match := regexp.MustCompile(`\bline ([0-9]+)\b`).FindStringSubmatch(err.Error())
	if len(match) != 2 {
		return 1
	}
	line, parseErr := strconv.Atoi(match[1])
	if parseErr != nil || line < 1 {
		return 1
	}
	return line
}

func javascriptProjectFeatureSections(source string) (map[string]string, error) {
	sections := make(map[string]string)
	var feature string
	featureStartLine := 0
	var section strings.Builder
	for lineNumber, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "// Project feature:") {
			if feature != "" {
				return nil, fmt.Errorf("nested project feature section at line %d", lineNumber+1)
			}
			feature = strings.TrimSpace(strings.TrimPrefix(trimmed, "// Project feature:"))
			if feature == "" {
				return nil, fmt.Errorf("unnamed project feature section at line %d", lineNumber+1)
			}
			if _, exists := sections[feature]; exists {
				return nil, fmt.Errorf("duplicate project feature section %q at line %d", feature, lineNumber+1)
			}
			featureStartLine = lineNumber + 1
			section.Reset()
			continue
		}
		if strings.HasPrefix(trimmed, "// End project feature:") {
			endFeature := strings.TrimSpace(strings.TrimPrefix(trimmed, "// End project feature:"))
			if feature == "" || endFeature != feature {
				return nil, fmt.Errorf("unmatched project feature end marker %q at line %d", endFeature, lineNumber+1)
			}
			sections[feature] = section.String()
			feature = ""
			featureStartLine = 0
			section.Reset()
			continue
		}
		if feature != "" {
			section.WriteString(line)
			section.WriteByte('\n')
		}
	}
	if feature != "" {
		return nil, fmt.Errorf("project feature section %q opened at line %d has no end marker", feature, featureStartLine)
	}
	return sections, nil
}

func TestJavaScriptProjectFeatureSectionErrorsIncludeSourceLine(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
		line   int
	}{
		{name: "nested", source: "// Project feature: search\n// Project feature: nested", want: "nested project feature section at line 2", line: 2},
		{name: "unnamed", source: "// Project feature: ", want: "unnamed project feature section at line 1", line: 1},
		{name: "duplicate", source: "// Project feature: search\n// End project feature: search\n\n// Project feature: search", want: `duplicate project feature section "search" at line 4`, line: 4},
		{name: "unmatched", source: "// End project feature: search", want: `unmatched project feature end marker "search" at line 1`, line: 1},
		{name: "unterminated", source: "// Project feature: search\nconst search = true;", want: `project feature section "search" opened at line 1 has no end marker`, line: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := javascriptProjectFeatureSections(test.source)
			if err == nil || err.Error() != test.want {
				t.Fatalf("javascriptProjectFeatureSections error = %v, want %q", err, test.want)
			}
			if line := javascriptProjectFeatureErrorLine(err); line != test.line {
				t.Fatalf("javascriptProjectFeatureErrorLine = %d, want %d", line, test.line)
			}
		})
	}
}

func javascriptCodeLineCount(source string) int {
	lines := 0
	inBlockComment := false
	for _, line := range strings.Split(source, "\n") {
		remaining := strings.TrimSpace(line)
		if remaining == "" {
			continue
		}
		if inBlockComment {
			if end := strings.Index(remaining, "*/"); end >= 0 {
				inBlockComment = false
				remaining = strings.TrimSpace(remaining[end+2:])
			} else {
				continue
			}
		}
		for strings.HasPrefix(remaining, "/*") {
			if end := strings.Index(remaining[2:], "*/"); end >= 0 {
				remaining = strings.TrimSpace(remaining[end+4:])
			} else {
				inBlockComment = true
				remaining = ""
				break
			}
		}
		if remaining != "" && !strings.HasPrefix(remaining, "//") {
			lines++
		}
	}
	return lines
}

func javascriptCodeLineAtCount(source string, target int) int {
	lines := strings.Split(source, "\n")
	for index := range lines {
		if javascriptCodeLineCount(strings.Join(lines[:index+1], "\n")) >= target {
			return index + 1
		}
	}
	return len(lines)
}

func TestJavaScriptBudgetDiagnosticIncludesCrossingLine(t *testing.T) {
	source := "// ignored\nconst first = true;\n/* ignored */\nconst second = true;\n"
	if line := javascriptCodeLineAtCount(source, 2); line != 4 {
		t.Fatalf("second JavaScript code line = %d, want source line 4", line)
	}
}

func TestProjectStylesheetFilesUseDocumentedNames(t *testing.T) {
	allowed := map[string]bool{
		"static/css/common.css": true, "static/css/components.css": true,
		"static/css/public.css": true, "static/css/admin.css": true,
	}
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" {
			return nil
		}
		if !allowed[name] {
			return fmt.Errorf("%s:1 [stylesheet-file] is outside the documented file list", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTemplatesKeepStylingAndScriptsOutOfHTML(t *testing.T) {
	styleAttribute := regexp.MustCompile(`(?i)\sstyle\s*=`)
	eventAttribute := regexp.MustCompile(`(?i)\son[a-z][a-z0-9_-]*\s*=`)
	styleElement := regexp.MustCompile(`(?i)<style\b`)
	scriptElement := regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
	jsonScriptType := regexp.MustCompile(`\btype\s*=\s*["']application/(?:ld\+)?json["']`)
	if err := fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".tmpl" {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for label, pattern := range map[string]*regexp.Regexp{
			"style attribute":      styleAttribute,
			"inline event handler": eventAttribute,
			"style element":        styleElement,
		} {
			if match := pattern.FindIndex(data); match != nil {
				return fmt.Errorf("%s:%d [template-inline-content] contains forbidden %s %q", name, sourceLine(data, match[0]), label, data[match[0]:match[1]])
			}
		}
		for _, indices := range scriptElement.FindAllSubmatchIndex(data, -1) {
			attributes := strings.ToLower(string(data[indices[2]:indices[3]]))
			body := strings.TrimSpace(string(data[indices[4]:indices[5]]))
			if regexp.MustCompile(`\bsrc\s*=`).MatchString(attributes) || body == "" {
				continue
			}
			if !jsonScriptType.MatchString(attributes) {
				return fmt.Errorf("%s:%d [template-inline-script] contains executable inline script markup", name, sourceLine(data, indices[0]))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestURLNodeListsUseResponsiveFlexLayout(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		".node-list { --code-block-flex: 1; --code-block-min-width: 0; display: flex; flex-direction: column; gap: var(--space-2); margin-block: 0; padding-inline: 0; list-style: none; }",
		".node-item { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }",
		".code-block { display: flex; min-width: var(--code-block-min-width, auto); flex: var(--code-block-flex, 0 1 auto);",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, rule, "url-list-layout", fmt.Sprintf("is missing required rule %q", rule)))
		}
	}
	forbidden := ".stats-grid, .feature-list, .node-list"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s", cssSourceDiagnostic("static/css/components.css", styles, forbidden, "url-list-layout", "URL lists still share the generic grid layout"))
	}
}

func TestLongValuesWithCopyControlsUseSingleLineScrollBoxes(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		".copy-value { display: inline-block; max-width: 100%; overflow-x: auto;",
		".copy-value > code, .copy-value > a { white-space: nowrap; }",
		".onion-address, .i2p-address { display: inline-block; max-width: 100%; overflow-x: auto;",
		"white-space: nowrap; -webkit-overflow-scrolling: touch;",
		".code-block { max-width: 100%; overflow-x: auto;",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, rule, "long-value-scroll-box", fmt.Sprintf("is missing required rule %q", rule)))
		}
	}
	for _, forbidden := range []string{".copy-value { display: flex", ".copy-value { flex-wrap:", ".copy-value { overflow-wrap:"} {
		if strings.Contains(string(styles), forbidden) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, forbidden, "long-value-scroll-box", fmt.Sprintf("still allows copyable long values to wrap through %q", forbidden)))
		}
	}
}

func TestButtonsUseCanonicalTokenizedRules(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		"min-height: var(--control-height, var(--size-md));",
		"border: var(--border-width) solid transparent;",
		"font: inherit;",
		"line-height: var(--line-height-tight);",
		".btn-primary:hover { background: color-mix(in srgb, var(--color-primary) 88%, var(--color-text)); }",
		".btn-secondary:hover { background: var(--color-bg-hover); }",
		".btn-danger:hover { background: color-mix(in srgb, var(--color-error) 88%, var(--color-text)); }",
		".btn-ghost:hover { background: var(--color-bg-hover); }",
		".btn:focus-visible { box-shadow: var(--focus-ring-offset); outline: none; }",
		".btn-sm { --control-height: var(--size-md); }",
		".btn-lg { --control-height: var(--size-lg); }",
		".btn-xl { --control-height: var(--size-xl); }",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, rule, "canonical-button", fmt.Sprintf("is missing required rule %q", rule)))
		}
	}
	for _, forbidden := range []string{".btn:hover { box-shadow:", ".btn-sm { min-height:", ".btn-lg { min-height:", ".btn-xl { min-height:"} {
		if strings.Contains(string(styles), forbidden) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, forbidden, "canonical-button", fmt.Sprintf("contains non-canonical rule %q", forbidden)))
		}
	}
}

func TestThemeButtonCustomizesIconThroughComponentProperties(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		".theme-button { --theme-button-icon-fill: none; --theme-button-icon-stroke: currentColor;",
		".icon { width: var(--icon-md); height: var(--icon-md); fill: var(--theme-button-icon-fill, initial); stroke: var(--theme-button-icon-stroke, initial); }",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, rule, "theme-icon-property", fmt.Sprintf("is missing required rule %q", rule)))
		}
	}
	forbidden := ".theme-button .icon"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s", cssSourceDiagnostic("static/css/components.css", styles, forbidden, "theme-icon-property", "theme button styles the shared icon through a cross-component selector"))
	}
}

func TestFeatureListsUseResponsiveSubcontentLayout(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		".feature-list { display: flex; flex-direction: column; gap: var(--space-3); margin: 0; padding: 0; list-style: none; }",
		".feature-list { flex-direction: row; flex-wrap: wrap; gap: var(--space-2) var(--space-6); }",
		".feature-enabled:has(.code-block), .feature-disabled:has(.code-block) { flex-basis: 100%; }",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("%s", cssSourceDiagnostic("static/css/components.css", styles, rule, "feature-list-layout", fmt.Sprintf("is missing required rule %q", rule)))
		}
	}
	forbidden := ".stats-grid, .feature-list { display: grid;"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s", cssSourceDiagnostic("static/css/components.css", styles, forbidden, "feature-list-layout", "feature lists still use the generic grid layout"))
	}
}

func TestEmbeddedStylesheetClassesUseDocumentedCatalog(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS catalog test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSClasses(string(ai), string(idea))
	for _, className := range []string{
		"flex", "items-center", "py-2", "rounded-md", "text-sm", "fas", "fa-copy", "svelte-1gf5iup", "tw-bg-opacity",
	} {
		if allowed[className] {
			sourceName := "AI.md"
			source := ai
			if !bytes.Contains(source, []byte(className)) {
				sourceName = "IDEA.md"
				source = idea
			}
			t.Errorf("%s", sourceFragmentDiagnostic(sourceName, source, className, "class-catalog", fmt.Sprintf("framework or compiled-component class %q was included in the documented CSS catalog", className)))
		}
	}
	unknown := make(map[string][]string)
	if err := fs.WalkDir(staticFiles, "static/css", func(stylesheet string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(stylesheet) != ".css" || exemptCatalogStylesheet(stylesheet) {
			return nil
		}
		data, err := staticFiles.ReadFile(stylesheet)
		if err != nil {
			return err
		}
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		for {
			grammar, _, value := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := cssParserErrorDiagnostic(stylesheet, data, parser); err != nil {
					return err
				}
				break
			}
			if grammar != css.BeginRulesetGrammar {
				continue
			}
			selector := strings.TrimSpace(string(value) + cssTokensString(parser.Values()))
			line := sourceLine(data, parser.Offset())
			for _, match := range cssClassName.FindAllStringSubmatch(selector, -1) {
				className := match[1]
				if !allowed[className] && !strings.HasPrefix(className, "page-") {
					unknown[className] = append(unknown[className], fmt.Sprintf("%s:%d: %s", stylesheet, line, selector))
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read embedded project stylesheets: %v", err)
	}
	if len(unknown) == 0 {
		return
	}
	classNames := make([]string, 0, len(unknown))
	for className := range unknown {
		classNames = append(classNames, className)
	}
	sort.Strings(classNames)
	for _, className := range classNames {
		sort.Strings(unknown[className])
		t.Errorf("%s [class-catalog] stylesheet class .%s is absent from the shared AI.md catalog and IDEA.md UI component table", strings.Join(unknown[className], "; "), className)
	}
}

func TestTemplateClassesHaveProjectStyles(t *testing.T) {
	classAttribute := regexp.MustCompile(`\bclass="([^"]*)"`)
	templateAction := regexp.MustCompile(`(?s){{.*?}}`)
	styled := make(map[string]bool)
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" || exemptCatalogStylesheet(name) {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, match := range cssClassName.FindAllStringSubmatch(string(data), -1) {
			styled[match[1]] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	missing := make(map[string][]string)
	if err := fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".tmpl" {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, attr := range classAttribute.FindAllStringSubmatchIndex(string(data), -1) {
			line := sourceLine(data, attr[0])
			classValue := templateAction.ReplaceAllString(string(data[attr[2]:attr[3]]), " ")
			classes := regexp.MustCompile(`[a-z][a-z0-9_-]*`).FindAllString(classValue, -1)
			hasStyledClass := false
			for _, className := range classes {
				if styled[className] {
					hasStyledClass = true
					break
				}
			}
			for _, className := range classes {
				if templateClassHasProjectStyle(className, hasStyledClass, styled[className]) {
					continue
				}
				missing[className] = append(missing[className], fmt.Sprintf("%s:%d", name, line))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for className, templates := range missing {
		t.Errorf("%s [template-class-rule] template class .%s has no project stylesheet rule", strings.Join(templates, ", "), className)
	}
}

func templateClassHasProjectStyle(className string, hasStyledClass, isStyled bool) bool {
	if isStyled || className == "g-recaptcha" || className == "h-captcha" {
		return true
	}
	hookOnly := strings.HasSuffix(className, "-") || strings.HasPrefix(className, "page-") ||
		strings.HasPrefix(className, "gallery-") || strings.HasPrefix(className, "badge-")
	return hookOnly && hasStyledClass
}

func TestTemplateClassHooksRequireAStyledClass(t *testing.T) {
	for _, test := range []struct {
		className        string
		hasStyled        bool
		isStyled         bool
		wantProjectStyle bool
	}{
		{className: "page-settings", wantProjectStyle: false},
		{className: "page-settings", hasStyled: true, wantProjectStyle: true},
		{className: "gallery-hover", wantProjectStyle: false},
		{className: "gallery-hover", hasStyled: true, wantProjectStyle: true},
		{className: "g-recaptcha", wantProjectStyle: true},
		{className: "section-card", isStyled: true, wantProjectStyle: true},
	} {
		t.Run(test.className, func(t *testing.T) {
			if got := templateClassHasProjectStyle(test.className, test.hasStyled, test.isStyled); got != test.wantProjectStyle {
				t.Errorf("templateClassHasProjectStyle(%q, %t, %t) = %t, want %t", test.className, test.hasStyled, test.isStyled, got, test.wantProjectStyle)
			}
		})
	}
}

func TestTemplateButtonsAvoidUndocumentedColorAndFeatureClasses(t *testing.T) {
	classAttribute := regexp.MustCompile(`\bclass="([^"]*)"`)
	templateAction := regexp.MustCompile(`{{.*?}}`)
	forbiddenColors := map[string]bool{
		"btn-success": true, "btn-warning": true, "btn-info": true, "btn-green": true,
	}
	if err := fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".tmpl" {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, attribute := range classAttribute.FindAllSubmatchIndex(data, -1) {
			line := sourceLine(data, attribute[0])
			classes := regexp.MustCompile(`[a-z][a-z0-9_-]*`).FindAllString(templateAction.ReplaceAllString(string(data[attribute[2]:attribute[3]]), " "), -1)
			hasButton := false
			hasFeature := false
			for _, className := range classes {
				hasButton = hasButton || className == "btn" || strings.HasPrefix(className, "btn-") && !strings.HasSuffix(className, "-")
				hasFeature = hasFeature || strings.HasPrefix(className, "feature-")
				if forbiddenColors[className] {
					return fmt.Errorf("%s:%d [button-color-class] uses forbidden button color class .%s", name, line, className)
				}
			}
			if hasButton && hasFeature {
				return fmt.Errorf("%s:%d [button-feature-class] puts a feature state class on a button", name, line)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedStylesheetCustomPropertiesUseCSSContract(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS custom-property test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSCustomProperties(string(ai), string(idea))
	propertyName := regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])(--[a-z][a-z0-9-]*)`)
	propertyDefinition := regexp.MustCompile(`(--[a-z][a-z0-9-]*)\s*:`)
	propertyReference := regexp.MustCompile(`(?i)var\(\s*(--[a-z][a-z0-9-]*)\b`)
	unknown := make(map[string][]string)
	definitions := make(map[string][]string)
	references := make(map[string]bool)
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" || exemptCatalogStylesheet(name) {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		inventory := stripCSSComments(data)
		for _, match := range propertyName.FindAllStringSubmatchIndex(string(inventory), -1) {
			line := sourceLine(data, match[0])
			property := string(data[match[2]:match[3]])
			if !allowed[property] {
				unknown[property] = append(unknown[property], fmt.Sprintf("%s:%d", name, line))
			}
		}
		for _, match := range propertyDefinition.FindAllStringSubmatchIndex(string(inventory), -1) {
			property := string(data[match[2]:match[3]])
			definitions[property] = append(definitions[property], fmt.Sprintf("%s:%d", name, sourceLine(data, match[0])))
		}
		for _, match := range propertyReference.FindAllStringSubmatch(string(inventory), -1) {
			references[match[1]] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for property, files := range unknown {
		t.Errorf("%s [custom-property-catalog] uses custom property %s outside the CSS contract", strings.Join(files, ", "), property)
	}
	projectProperties := documentedCSSCustomProperties("", string(idea))
	for property, locations := range unusedCSSComponentProperties(definitions, references, projectProperties) {
		t.Errorf("%s [unused-custom-property] defines component or project property %s without using it", strings.Join(locations, ", "), property)
	}
	scaleTokens, err := cssReferenceScaleTokens(string(ai))
	if err != nil {
		t.Fatal(cssReferenceScaleDiagnostic(string(ai), err))
	}
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	tokenDefinitions := cssCustomPropertyDefinitionsInLayer(common, "tokens")
	for _, property := range missingCSSReferenceScaleTokens(scaleTokens, tokenDefinitions) {
		t.Errorf("static/css/common.css:1 [reference-scale-token] is missing required CSS Variable Reference scale token %s in the tokens layer", property)
	}
}

func cssReferenceScaleDiagnostic(ai string, err error) string {
	const marker = "## CSS Variable Reference"
	line := 1
	if sectionStart := strings.Index(ai, marker); sectionStart >= 0 {
		line = sourceLine([]byte(ai), sectionStart)
		if codeStart := strings.Index(ai[sectionStart:], "```css"); codeStart >= 0 {
			line = sourceLine([]byte(ai), sectionStart+codeStart)
		}
	}
	return fmt.Sprintf("AI.md:%d [reference-scale-token] %v", line, err)
}

func TestCSSReferenceScaleDiagnosticIncludesSourceLocation(t *testing.T) {
	missingMarker := cssReferenceScaleDiagnostic("no reference section\n", errors.New("missing CSS Variable Reference"))
	if missingMarker != "AI.md:1 [reference-scale-token] missing CSS Variable Reference" {
		t.Fatalf("missing-marker diagnostic = %q", missingMarker)
	}
	source := "## CSS Variable Reference\n\n```css\n--custom-value: 1px;\n```\n"
	_, err := cssReferenceScaleTokens(source)
	if err == nil {
		t.Fatal("reference without scale tokens unexpectedly passed")
	}
	got := cssReferenceScaleDiagnostic(source, err)
	if !strings.HasPrefix(got, "AI.md:3 [reference-scale-token]") {
		t.Fatalf("missing-scale diagnostic = %q, want code-block source line and rule", got)
	}
}

func cssReferenceScaleTokens(ai string) (map[string]int, error) {
	const marker = "## CSS Variable Reference"
	start := strings.Index(ai, marker)
	if start < 0 {
		return nil, fmt.Errorf("AI.md is missing %q", marker)
	}
	sectionEnd := strings.Index(ai[start+len(marker):], "\n## ")
	if sectionEnd >= 0 {
		sectionEnd += start + len(marker)
	} else {
		sectionEnd = len(ai)
	}
	section := ai[start:sectionEnd]
	codeStart := strings.Index(section, "```css")
	if codeStart < 0 {
		return nil, fmt.Errorf("AI.md CSS Variable Reference is missing its CSS code block")
	}
	codeStart = strings.IndexByte(section[codeStart:], '\n') + codeStart + 1
	codeEnd := strings.Index(section[codeStart:], "```")
	if codeEnd < 0 {
		return nil, fmt.Errorf("AI.md CSS Variable Reference CSS code block is not closed")
	}
	codeEnd += codeStart
	code := section[codeStart:codeEnd]
	prefixes := []string{"--font-size-", "--line-height-", "--font-weight-", "--space-", "--radius-", "--shadow-", "--z-", "--transition-"}
	definition := regexp.MustCompile(`(?m)^\s*(--[a-z][a-z0-9-]*)\s*:`)
	result := make(map[string]int)
	for _, match := range definition.FindAllStringSubmatchIndex(code, -1) {
		name := code[match[2]:match[3]]
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				result[name] = sourceLine([]byte(ai), start+codeStart+match[0])
				break
			}
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("AI.md CSS Variable Reference has no scale-token definitions")
	}
	return result, nil
}

func cssCustomPropertyDefinitionsInLayer(source []byte, wantedLayer string) map[string]int {
	parser := css.NewParser(parse.NewInput(bytes.NewReader(source)), false)
	layer := ""
	layerStack := make([]string, 0, 4)
	definitions := make(map[string]int)
	for {
		grammar, _, value := parser.Next()
		if grammar == css.ErrorGrammar {
			break
		}
		switch grammar {
		case css.BeginAtRuleGrammar:
			layerStack = append(layerStack, layer)
			atRule := strings.ToLower(strings.TrimSpace(string(value) + cssTokensString(parser.Values())))
			if strings.HasPrefix(atRule, "@layer ") {
				layer = strings.TrimSpace(strings.TrimPrefix(atRule, "@layer "))
			}
		case css.EndAtRuleGrammar:
			if len(layerStack) > 0 {
				layer = layerStack[len(layerStack)-1]
				layerStack = layerStack[:len(layerStack)-1]
			}
		case css.CustomPropertyGrammar:
			if layer == wantedLayer {
				definitions[strings.TrimSpace(string(value))] = sourceLine(source, parser.Offset())
			}
		}
	}
	return definitions
}

func missingCSSReferenceScaleTokens(required, definitions map[string]int) []string {
	missing := make([]string, 0)
	for name := range required {
		if definitions[name] == 0 {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

func TestMissingCSSReferenceScaleTokens(t *testing.T) {
	required := map[string]int{"--font-size-xs": 1, "--space-24": 2, "--transition-fast": 3}
	definitions := map[string]int{"--font-size-xs": 10, "--transition-fast": 20}
	if got := missingCSSReferenceScaleTokens(required, definitions); !reflect.DeepEqual(got, []string{"--space-24"}) {
		t.Fatalf("missingCSSReferenceScaleTokens() = %v, want [--space-24]", got)
	}
}

func TestVendoredAssetsHaveManifestRows(t *testing.T) {
	entries, err := staticFiles.ReadDir("static/vendor")
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := staticFiles.ReadFile("static/vendor/VENDOR.md")
	if err != nil {
		t.Fatalf("static/vendor/VENDOR.md:1 [vendor-manifest] required when vendored assets exist: %v", err)
	}
	rows := parseVendorManifestPages(string(manifest))
	for _, entry := range entries {
		if entry.Name() == "VENDOR.md" {
			continue
		}
		if !entry.IsDir() {
			t.Errorf("static/vendor/VENDOR.md:1 [vendor-layout] %s must be inside a named vendor directory", entry.Name())
			continue
		}
		row, ok := rows[entry.Name()]
		if !ok {
			t.Errorf("static/vendor/VENDOR.md:1 [vendor-manifest] missing name, version, license, and page row for %s", entry.Name())
			continue
		}
		if row.version == "" || row.license == "" || row.page == "" {
			t.Errorf("static/vendor/VENDOR.md:%d [vendor-manifest] %s row requires version, license, and loading page fields", row.line, entry.Name())
		}
		assetCount := 0
		if err := fs.WalkDir(staticFiles, "static/vendor/"+entry.Name(), func(name string, asset fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !asset.IsDir() {
				assetCount++
			}
			return nil
		}); err != nil {
			t.Errorf("static/vendor/VENDOR.md:%d [vendor-assets] cannot inspect %s: %v", row.line, entry.Name(), err)
		}
		if assetCount == 0 {
			t.Errorf("static/vendor/VENDOR.md:%d [vendor-assets] %s directory has no assets", row.line, entry.Name())
		}
	}
}

func TestVendoredAssetsLoadOnlyOnTheirManifestPage(t *testing.T) {
	manifest, manifestErr := staticFiles.ReadFile("static/vendor/VENDOR.md")
	if manifestErr != nil && !errors.Is(manifestErr, fs.ErrNotExist) {
		t.Fatal(manifestErr)
	}
	rows := parseVendorManifestPages(string(manifest))
	loads := make(map[string]map[string]int)
	assetReference := regexp.MustCompile(`/static/vendor/([a-zA-Z0-9._/-]+)`)
	if err := fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, match := range assetReference.FindAllSubmatchIndex(data, -1) {
			line := sourceLine(data, match[0])
			asset := path.Clean("static/vendor/" + string(data[match[2]:match[3]]))
			if asset != "static/vendor" && !strings.HasPrefix(asset, "static/vendor/") {
				return errors.New(cssRuleDiagnostic(name, data, match[0], "vendor-reference", fmt.Sprintf("asset escapes static/vendor: %s", asset)))
			}
			if _, err := staticFiles.ReadFile(asset); err != nil {
				return errors.New(cssRuleDiagnostic(name, data, match[0], "vendor-reference", fmt.Sprintf("missing vendor asset %s: %v", asset, err)))
			}
			vendor := strings.Split(strings.TrimPrefix(asset, "static/vendor/"), "/")[0]
			row, ok := rows[vendor]
			if !ok {
				return errors.New(cssRuleDiagnostic(name, data, match[0], "vendor-manifest", fmt.Sprintf("vendor %s has no static/vendor/VENDOR.md row", vendor)))
			}
			if row.version == "" || row.license == "" || row.page == "" {
				return fmt.Errorf("static/vendor/VENDOR.md:%d [vendor-manifest] %s row requires version, license, and loading page fields", row.line, vendor)
			}
			if !vendorPageMatchesTemplate(row.page, name) {
				return fmt.Errorf("static/vendor/VENDOR.md:%d [vendor-page] declares page %q for %s, but %s:%d loads it", row.line, row.page, vendor, name, line)
			}
			if loads[vendor] == nil {
				loads[vendor] = make(map[string]int)
			}
			loads[vendor][name] = line
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for vendor, pages := range loads {
		if len(pages) != 1 {
			names := make([]string, 0, len(pages))
			for name := range pages {
				names = append(names, name)
			}
			sort.Strings(names)
			locations := make([]string, 0, len(names))
			for _, name := range names {
				locations = append(locations, fmt.Sprintf("%s:%d", name, pages[name]))
			}
			t.Errorf("%s [vendor-page] vendor %s loads from multiple templates %s; declare and load it on one page only", locations[0], vendor, strings.Join(locations, ", "))
		}
	}
}

type vendorManifestPage struct {
	version string
	license string
	page    string
	line    int
}

func parseVendorManifestPages(manifest string) map[string]vendorManifestPage {
	pages := make(map[string]vendorManifestPage)
	for lineNumber, line := range strings.Split(manifest, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) < 4 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(cells[0]), "`")
		if name == "" || strings.EqualFold(name, "name") || strings.HasPrefix(name, "-") {
			continue
		}
		pages[name] = vendorManifestPage{version: strings.TrimSpace(cells[1]), license: strings.TrimSpace(cells[2]), page: strings.TrimSpace(cells[3]), line: lineNumber + 1}
	}
	return pages
}

func cssRuleDiagnostic(name string, source []byte, offset int, rule, message string) string {
	return fmt.Sprintf("%s:%d [%s] %s", name, sourceLine(source, offset), rule, message)
}

func TestVendorDiagnosticsIncludeSourceLinesAndRules(t *testing.T) {
	template := []byte("<head>\n<script src=\"/static/vendor/chart/missing.js\"></script>\n</head>")
	match := regexp.MustCompile(`/static/vendor/([a-zA-Z0-9._/-]+)`).FindSubmatchIndex(template)
	if len(match) != 4 {
		t.Fatal("vendor fixture did not contain its asset reference")
	}
	diagnostic := cssRuleDiagnostic("template/page/chart.tmpl", template, match[0], "vendor-reference", "missing vendor asset")
	if diagnostic != "template/page/chart.tmpl:2 [vendor-reference] missing vendor asset" {
		t.Fatalf("vendor asset diagnostic = %q", diagnostic)
	}

	rows := parseVendorManifestPages("| Name | Version | License | Page |\n|------|---------|---------|------|\n| `chart` | 1.0 | MIT | /server/docs/chart |\n")
	row, ok := rows["chart"]
	if !ok || row.line != 3 || row.page != "/server/docs/chart" {
		t.Fatalf("vendor manifest row = %#v, present %t", row, ok)
	}
	manifestDiagnostic := fmt.Sprintf("static/vendor/VENDOR.md:%d [vendor-page] page does not match", row.line)
	if manifestDiagnostic != "static/vendor/VENDOR.md:3 [vendor-page] page does not match" {
		t.Fatalf("vendor manifest diagnostic = %q", manifestDiagnostic)
	}
}

func vendorPageMatchesTemplate(page, templateName string) bool {
	if !strings.HasPrefix(templateName, "template/page/") || !strings.HasSuffix(templateName, ".tmpl") {
		return false
	}
	stem := strings.TrimSuffix(path.Base(templateName), ".tmpl")
	declared := strings.TrimSpace(page)
	if declared == templateName || declared == stem {
		return true
	}
	if strings.HasPrefix(declared, "/") {
		routePage := path.Base(strings.TrimSuffix(declared, "/"))
		return routePage == stem || strings.HasSuffix(stem, "_"+routePage)
	}
	return false
}

func TestVendorPageMatchesTemplate(t *testing.T) {
	for _, test := range []struct {
		page     string
		template string
		want     bool
	}{
		{page: "docs_swagger", template: "template/page/docs_swagger.tmpl", want: true},
		{page: "/server/docs/swagger", template: "template/page/docs_swagger.tmpl", want: true},
		{page: "/server/docs/graphql", template: "template/page/docs_swagger.tmpl", want: false},
		{page: "docs_swagger", template: "template/partial/scripts.tmpl", want: false},
	} {
		if got := vendorPageMatchesTemplate(test.page, test.template); got != test.want {
			t.Errorf("vendorPageMatchesTemplate(%q, %q) = %t, want %t", test.page, test.template, got, test.want)
		}
	}
}

func unusedCSSComponentProperties(definitions map[string][]string, references map[string]bool, projectProperties map[string]bool) map[string][]string {
	unused := make(map[string][]string)
	for property, locations := range definitions {
		if (strings.HasPrefix(property, "--component-") || projectProperties[property]) && !references[property] {
			unused[property] = locations
		}
	}
	return unused
}

func documentedCSSCustomProperties(ai, idea string) map[string]bool {
	allowed := make(map[string]bool)
	const cssContractStart = "## CSS System (the one definition)"
	const cssContractEnd = "## Reuse Before Creating"
	start := strings.Index(ai, cssContractStart)
	end := strings.Index(ai, cssContractEnd)
	if start >= 0 && end > start {
		section := ai[start:end]
		for property := range cssCustomPropertiesInContract(section) {
			allowed[property] = true
		}
		if properties := regexp.MustCompile(`(?m)^\| \*\*Component properties\*\*\s*\|([^\n]+)`).FindStringSubmatch(section); len(properties) == 2 {
			for _, match := range regexp.MustCompile(`--[a-z][a-z0-9-]*`).FindAllString(properties[1], -1) {
				allowed[match] = true
			}
		}
		allowed["--toast-duration"] = true
		allowed["--toast-duration-warning"] = true
	}
	const projectComponents = "### UI components"
	if start := strings.Index(idea, projectComponents); start >= 0 {
		section := idea[start+len(projectComponents):]
		if end := strings.Index(section, "\n### "); end >= 0 {
			section = section[:end]
		}
		for _, match := range regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])(--[a-z][a-z0-9-]*)`).FindAllStringSubmatch(section, -1) {
			allowed[match[1]] = true
		}
	}
	return allowed
}

func TestDocumentedCSSCustomPropertiesExcludeClassModifiers(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS catalog test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSCustomProperties(string(ai), string(idea))
	for _, property := range []string{"--toggle-size", "--control-height", "--toast-duration", "--code-block-flex"} {
		if !allowed[property] {
			t.Errorf("documented custom property %s was rejected", property)
		}
	}
	for _, modifier := range []string{"--block", "--error", "--wide", "--hero"} {
		if allowed[modifier] {
			t.Errorf("class modifier %s was accepted as a custom property", modifier)
		}
	}
}

func cssCustomPropertiesInContract(content string) map[string]bool {
	properties := make(map[string]bool)
	for _, match := range regexp.MustCompile(`(?i)\bvar\(\s*(--[a-z][a-z0-9-]*)\b`).FindAllStringSubmatch(content, -1) {
		properties[match[1]] = true
	}
	for _, match := range regexp.MustCompile(`(?m)(?:^|[\s{])(--[a-z][a-z0-9-]*)\s*:`).FindAllStringSubmatch(content, -1) {
		properties[match[1]] = true
	}
	return properties
}

func TestCSSContractCustomPropertyInventoryIgnoresClassModifiers(t *testing.T) {
	content := `.btn--block .alert--error { color: var(--color-text); width: var(--container-sm); }
:root { --component-card-gap: var(--space-4); }`
	properties := cssCustomPropertiesInContract(content)
	for _, property := range []string{"--color-text", "--container-sm", "--component-card-gap", "--space-4"} {
		if !properties[property] {
			t.Errorf("documented custom property %s was not inventoried", property)
		}
	}
	for _, classModifier := range []string{"--block", "--error"} {
		if properties[classModifier] {
			t.Errorf("class modifier %s was inventoried as a custom property", classModifier)
		}
	}
}

func TestComponentGallerySizesMatchDocumentedStyles(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS catalog test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	componentSource, err := os.ReadFile(filepath.Join(projectRoot, "src/server/debug_components.go"))
	if err != nil {
		t.Fatal(err)
	}
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSClasses(string(ai), string(idea))
	styled := make(map[string]bool)
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" || exemptCatalogStylesheet(name) {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, match := range cssClassName.FindAllStringSubmatch(string(data), -1) {
			styled[match[1]] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{
		"ButtonSizes": "btn", "InputSizes": "input", "ToggleSizes": "toggle", "TileSizes": "tile",
	}
	for field, block := range fields {
		pattern := regexp.MustCompile(field + `:\s*\[\]string\{([^}]*)\}`)
		match := pattern.FindSubmatchIndex(componentSource)
		if len(match) != 4 {
			t.Fatalf("src/server/debug_components.go:1 [component-gallery-inventory] component gallery does not define %s", field)
		}
		sizePattern := regexp.MustCompile(`"([a-z]+)"`)
		sizes := sizePattern.FindAllSubmatchIndex(componentSource[match[2]:match[3]], -1)
		if len(sizes) == 0 {
			t.Fatalf("src/server/debug_components.go:%d [component-gallery-inventory] component gallery %s is empty", sourceLine(componentSource, match[0]), field)
		}
		for _, size := range sizes {
			line := sourceLine(componentSource, match[2]+size[0])
			className := block + "-" + string(componentSource[match[2]+size[2]:match[2]+size[3]])
			if !allowed[className] {
				t.Errorf("src/server/debug_components.go:%d [component-gallery-class] component gallery emits undocumented size class .%s", line, className)
			}
			if !styled[className] {
				t.Errorf("src/server/debug_components.go:%d [component-gallery-style] component gallery size class .%s has no stylesheet rule", line, className)
			}
		}
	}
}

func TestDynamicTemplateClassesHaveDocumentedStyles(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS catalog test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSClasses(string(ai), string(idea))
	styled := make(map[string]bool)
	for _, name := range []string{"static/css/common.css", "static/css/components.css"} {
		styles, err := staticFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range cssClassName.FindAllStringSubmatch(string(styles), -1) {
			styled[match[1]] = true
		}
	}
	classes := make(map[string]bool)
	for _, value := range []string{"dark", "light", "auto"} {
		classes[themeClass(value)] = true
	}
	for _, value := range []string{"healthy", "degraded", "restart_required", "unknown"} {
		classes[healthStatusClass(value)] = true
	}
	for _, value := range []string{"ok", "healthy", "degraded", "unknown"} {
		classes[checkStatusClass(value)] = true
	}
	for _, value := range []string{"production", "development", "test", "unknown"} {
		classes["badge-"+healthModeBadge(value)] = true
	}
	for _, value := range []string{"active", "expired", "revoked", "unknown"} {
		classes["badge-"+tokenBadgeVariant(value)] = true
	}
	for _, value := range []string{"success", "info", "warning", "error"} {
		classes["site-banner-"+value] = true
		classes["flash-"+value] = true
	}
	tokenSource, err := os.ReadFile(filepath.Join(projectRoot, "src/server/owner_tokens.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`Class:\s*"([^"]+)"`).FindAllSubmatch(tokenSource, -1) {
		for _, className := range strings.Fields(string(match[1])) {
			classes[className] = true
		}
	}
	classes["feature-enabled"] = true
	classes["feature-disabled"] = true
	locations := make(map[string][]string)
	addLocation := func(classNames []string, location string) {
		for _, className := range classNames {
			locations[className] = append(locations[className], location)
		}
	}
	classFunctionLocation := func(file, function string) string {
		source, err := os.ReadFile(filepath.Join(projectRoot, filepath.FromSlash(file)))
		if err != nil {
			t.Fatalf("read dynamic class source %s: %v", file, err)
		}
		anchor := []byte("func " + function + "(")
		offset := bytes.Index(source, anchor)
		if offset < 0 {
			t.Fatalf("dynamic class function %s not found in %s", function, file)
		}
		return fmt.Sprintf("%s:%d", file, sourceLine(source, offset))
	}
	fileLocation := func(file, anchor string) string {
		data, err := webTemplateFiles.ReadFile(filepath.ToSlash(file))
		if err != nil {
			t.Fatalf("read dynamic template source %s: %v", file, err)
		}
		offset := bytes.Index(data, []byte(anchor))
		if offset < 0 {
			t.Fatalf("dynamic class source %q not found in %s", anchor, file)
		}
		return fmt.Sprintf("%s:%d", filepath.ToSlash(file), sourceLine(data, offset))
	}
	addLocation([]string{"theme-dark", "theme-light", "theme-auto"}, classFunctionLocation("src/server/public_pages.go", "themeClass"))
	addLocation([]string{"status-ok", "status-warning", "status-error"}, classFunctionLocation("src/server/public_pages.go", "healthStatusClass"))
	addLocation([]string{"status-ok", "status-warning", "status-error"}, classFunctionLocation("src/server/public_pages.go", "checkStatusClass"))
	addLocation([]string{"badge-ok", "badge-info", "badge-neutral"}, classFunctionLocation("src/server/public_pages.go", "healthModeBadge"))
	addLocation([]string{"badge-ok", "badge-warning", "badge-neutral"}, classFunctionLocation("src/server/owner_tokens.go", "tokenBadgeVariant"))
	addLocation([]string{"site-banner-success", "site-banner-info", "site-banner-warning", "site-banner-error"}, fileLocation("template/partial/banners.tmpl", `class="site-banner site-banner-`))
	addLocation([]string{"flash-success", "flash-info", "flash-warning", "flash-error"}, fileLocation("template/partial/banners.tmpl", `class="flash-message flash-`))
	addLocation([]string{"feature-enabled", "feature-disabled"}, fileLocation("template/page/public.tmpl", `class="{{if .Health.Features.Zipcodes}}`))
	for _, match := range regexp.MustCompile(`Class:\s*"([^"]+)"`).FindAllSubmatchIndex(tokenSource, -1) {
		location := fmt.Sprintf("src/server/owner_tokens.go:%d", sourceLine(tokenSource, match[0]))
		for _, className := range strings.Fields(string(tokenSource[match[2]:match[3]])) {
			locations[className] = append(locations[className], location)
		}
	}
	for className := range classes {
		classLocations := locations[className]
		fallbackLocation := classFunctionLocation("src/server/css_catalog_test.go", "TestDynamicTemplateClassesHaveDocumentedStyles")
		if len(classLocations) == 0 {
			t.Error(dynamicClassDiagnostic(nil, fallbackLocation, fmt.Sprintf("dynamic template class .%s has no source location inventory", className)))
			continue
		}
		if !allowed[className] {
			t.Error(dynamicClassDiagnostic(classLocations, fallbackLocation, fmt.Sprintf("dynamic template class .%s is absent from AI.md and IDEA.md", className)))
		}
		if !styled[className] {
			t.Error(dynamicClassDiagnostic(classLocations, fallbackLocation, fmt.Sprintf("no project stylesheet rule styles dynamic template class .%s", className)))
		}
	}
}

func TestDynamicTemplateClassExpressionsAreExplicitlyReviewed(t *testing.T) {
	classAttribute := regexp.MustCompile(`\bclass="([^"]*)"`)
	templateAction := regexp.MustCompile(`{{.*?}}`)
	allowedActions := map[string]bool{
		"{{.}}": true, "{{.Badge}}": true, "{{.Class}}": true, "{{.ContainerClass}}": true,
		"{{.Theme}}": true, "{{.Type}}": true, "{{.VisitorFlash.Type}}": true,
		"{{checkStatusClass .Health.Checks.Cache}}":        true,
		"{{checkStatusClass .Health.Checks.Database}}":     true,
		"{{checkStatusClass .Health.Checks.Disk}}":         true,
		"{{checkStatusClass .Health.Checks.I2P}}":          true,
		"{{checkStatusClass .Health.Checks.Scheduler}}":    true,
		"{{checkStatusClass .Health.Checks.Tor}}":          true,
		"{{checkStatusClass .Health.Checks.Zipcodes}}":     true,
		"{{checkStatusClass .Health.Features.I2P.Status}}": true,
		"{{checkStatusClass .Health.Features.Tor.Status}}": true,
		"{{checkStatusClass .Status}}":                     true,
		"{{else}}":                                         true, "{{end}}": true,
		"{{healthModeBadge .Health.Mode}}":       true,
		"{{healthStatusClass .Health.Status}}":   true,
		"{{if .ContainerClass}}":                 true,
		"{{if .Health.Features.Cache.Fallback}}": true,
		"{{if .Health.Features.Zipcodes}}":       true,
		"{{if .IsHome}}":                         true, "{{if .Primary}}": true, "{{if .ResultError}}": true,
		"{{themeClass .Theme}}": true,
	}
	if err := fs.WalkDir(webTemplateFiles, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".tmpl" {
			return nil
		}
		data, err := webTemplateFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, attribute := range classAttribute.FindAllSubmatchIndex(data, -1) {
			line := sourceLine(data, attribute[0])
			for _, action := range templateAction.FindAll(data[attribute[2]:attribute[3]], -1) {
				if !allowedActions[string(action)] {
					return fmt.Errorf("%s:%d [dynamic-class-expression] has unreviewed expression %s", name, line, action)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedStylesheetsUseDocumentedCustomProperties(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate CSS custom-property test source")
	}
	projectRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	ai, err := os.ReadFile(filepath.Join(projectRoot, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	idea, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := documentedCSSCustomProperties(string(ai), string(idea))
	propertyName := regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])(--[a-z][a-z0-9-]*)`)
	unknown := make(map[string][]string)
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" || exemptCatalogStylesheet(name) {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		inventory := stripCSSComments(data)
		for _, match := range propertyName.FindAllStringSubmatchIndex(string(inventory), -1) {
			line := sourceLine(data, match[0])
			property := string(data[match[2]:match[3]])
			if !allowed[property] {
				unknown[property] = append(unknown[property], fmt.Sprintf("%s:%d", name, line))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for property, files := range unknown {
		t.Errorf("%s [custom-property-catalog] uses stylesheet custom property %s outside the AI.md and IDEA.md contract", strings.Join(files, ", "), property)
	}
}

func documentedCSSClasses(ai, idea string) map[string]bool {
	allowed := make(map[string]bool)
	const catalogStart = "### Layout primitives"
	const projectStart = "**Project components.**"
	start := strings.Index(ai, catalogStart)
	if start < 0 {
		return allowed
	}
	end := strings.Index(ai[start:], projectStart)
	if end < 0 {
		return allowed
	}
	catalog := ai[start : start+end]
	addCSSClasses(allowed, catalog)
	addCSSUtilityExpansions(allowed, catalog)
	addCSSComponentVariants(allowed, catalog)
	namingStart := strings.Index(ai, "### Naming\n\n| Kind | Form | Example |")
	layoutStart := strings.Index(ai, "### Layout primitives")
	if namingStart >= 0 && layoutStart > namingStart {
		for _, line := range strings.Split(ai[namingStart:layoutStart], "\n") {
			if strings.HasPrefix(line, "| State |") {
				addCSSClasses(allowed, line)
				break
			}
		}
	}
	for _, theme := range []string{"dark", "light", "auto"} {
		allowed["theme-"+theme] = true
	}
	if strings.Contains(ai, ".site-main") {
		allowed["site-main"] = true
	}
	addCSSProjectComponents(allowed, idea)
	return allowed
}

func addCSSClasses(allowed map[string]bool, text string) {
	for _, match := range cssClassName.FindAllStringSubmatch(text, -1) {
		allowed[match[1]] = true
	}
}

func addCSSUtilityExpansions(allowed map[string]bool, catalog string) {
	for _, match := range cssCatalogUtility.FindAllStringSubmatch(catalog, -1) {
		for _, suffix := range strings.Split(match[2], ",") {
			allowed[match[1]+"-"+suffix] = true
		}
	}
}

func addCSSComponentVariants(allowed map[string]bool, catalog string) {
	start := strings.Index(catalog, "### Component catalog")
	if start < 0 {
		return
	}
	end := strings.Index(catalog[start:], "### Feature components and exempt CSS")
	if end < 0 {
		return
	}
	for _, line := range strings.Split(catalog[start:start+end], "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 6 {
			continue
		}
		blocks := cssClassName.FindAllStringSubmatch(cells[2], -1)
		if len(blocks) == 0 {
			continue
		}
		block := blocks[0][1]
		component := strings.TrimSpace(cells[1])
		switch component {
		case "Toast":
			block = "toast"
		case "Table":
			block = "data-table"
		}
		for _, match := range regexp.MustCompile(`-{1,2}[a-z][a-z0-9_-]*`).FindAllString(cells[3], -1) {
			allowed[block+match] = true
		}
		for _, size := range []string{"sm", "lg", "xl"} {
			if strings.Contains(cells[4], size) {
				allowed[block+"-"+size] = true
			}
		}
	}
}

func addCSSProjectComponents(allowed map[string]bool, idea string) {
	const marker = "### UI components"
	start := strings.Index(idea, marker)
	if start < 0 {
		return
	}
	inTable := false
	for _, line := range strings.Split(idea[start+len(marker):], "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "|") {
			inTable = true
			addCSSClasses(allowed, line)
			continue
		}
		if inTable {
			break
		}
	}
}

func exemptCatalogStylesheet(stylesheet string) bool {
	return path.Base(stylesheet) == "swagger-theme.css" || path.Base(stylesheet) == "graphql-theme.css"
}
