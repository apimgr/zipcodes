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
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

var cssClassName = regexp.MustCompile(`\.([a-z][a-z0-9_-]*)`)
var cssCatalogUtility = regexp.MustCompile(`\.([a-z][a-z0-9_-]*)-\{([0-9,]+)\}`)
var copyButtonMarkup = regexp.MustCompile(`(?s)<button\b[^>]*class="[^"]*\bcopy-btn\b[^"]*"[^>]*>`)

func dynamicClassDiagnostic(locations []string, message string) string {
	if len(locations) == 0 {
		return "unknown source: " + message
	}
	return strings.Join(locations, ", ") + ": " + message
}

func cssCatalogParseError(name string, source []byte, offset int, err error) error {
	return fmt.Errorf("%s:%d CSS parse error: %w", name, sourceLine(source, offset), err)
}

func TestCSSCatalogParseErrorsIncludeSourceLocation(t *testing.T) {
	source := []byte(".valid {\n  color: var(--color-text)\n}\ninvalid { color: ; }")
	diagnostic := cssCatalogParseError("static/css/components.css", source, len(source), errors.New("unexpected token"))
	want := "static/css/components.css:4 CSS parse error: unexpected token"
	if diagnostic.Error() != want {
		t.Fatalf("CSS catalog parse diagnostic = %q, want %q", diagnostic, want)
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
	diagnostic := dynamicClassDiagnostic([]string{"template/page/public.tmpl:18"}, "no project stylesheet rule styles dynamic class .feature-enabled")
	if !strings.HasPrefix(diagnostic, "template/page/public.tmpl:18:") {
		t.Fatalf("dynamic class diagnostic = %q, want a file and source line", diagnostic)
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
		return name + " (missing fragment; no source line exists)"
	}
	return fmt.Sprintf("%s:%d", name, sourceLine(source, offset))
}

func TestCSSSourceLocationReportsMatchedLineAndMissingRule(t *testing.T) {
	source := []byte(".first { color: red; }\n.second { color: blue; }\n")
	if got := cssSourceLocation("static/css/components.css", source, ".second {"); got != "static/css/components.css:2" {
		t.Fatalf("matched CSS location = %q, want line 2", got)
	}
	if got := cssSourceLocation("static/css/components.css", source, ".missing {"); got != "static/css/components.css (missing fragment; no source line exists)" {
		t.Fatalf("missing CSS location = %q", got)
	}
}

func TestCopyButtonsUseTranslatedFeedbackState(t *testing.T) {
	appJS, err := staticFiles.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(appJS), "classList.add('is-copied')") || !strings.Contains(string(appJS), "classList.remove('is-copied')") {
		t.Fatal("copy feedback JavaScript does not toggle the is-copied state")
	}
	if !strings.Contains(string(appJS), "closest('[data-js-copy]')") || strings.Contains(string(appJS), "closest('[data-copy]')") {
		t.Fatal("copy feedback JavaScript does not use the specified data-js-copy hook")
	}
	if strings.Contains(string(appJS), "classList.add('copied')") || strings.Contains(string(appJS), "classList.remove('copied')") {
		t.Fatal("copy feedback JavaScript still uses the obsolete copied state")
	}
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(styles), ".copy-btn.is-copied") || strings.Contains(string(styles), ".copy-btn.copied") {
		t.Fatal("copy feedback stylesheet does not match the is-copied state")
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
		for _, button := range copyButtonMarkup.FindAll(data, -1) {
			buttons++
			if !bytes.Contains(button, []byte(`data-js-copy`)) || !bytes.Contains(button, []byte(`data-copied-label="{{t `)) || !bytes.Contains(button, []byte(`"common.copied"`)) || !bytes.Contains(button, []byte(`aria-live="polite"`)) {
				return errors.New("embedded template has a copy button without its translated, announced success label")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if buttons == 0 {
		t.Fatal("no copy buttons were found in embedded templates")
	}
}

func TestCredentialCopyControlsUseVisibleText(t *testing.T) {
	template, err := webTemplateFiles.ReadFile("template/page/tokens_manage.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{`.PrimaryRaw`, `.Raw`} {
		if bytes.Contains(template, []byte(`data-copy="{{`+credential+`}}"`)) {
			t.Errorf("credential %s is embedded in a copy-control attribute", credential)
		}
	}
	appJS, err := staticFiles.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(appJS, []byte("button.closest('.copy-value')?.querySelector('code')?.textContent")) {
		t.Fatal("copy handler does not read the paired visible credential value")
	}
}

func TestProjectJavaScriptAvoidsMarkupInjectionSinks(t *testing.T) {
	forbidden := regexp.MustCompile(`(?i)\b(?:innerHTML|insertAdjacentHTML|document\s*\.\s*write|eval\s*\(|new\s+Function\s*\()`)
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
		if match := forbidden.Find(data); match != nil {
			return fmt.Errorf("%s:%d uses forbidden JavaScript markup sink %q", name, sourceLine(data, bytes.Index(data, match)), match)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestJavaScriptSinkDiagnosticIncludesSourceLine(t *testing.T) {
	source := []byte("const safe = true;\nnode.innerHTML = value;\n")
	forbidden := regexp.MustCompile(`(?i)\b(?:innerHTML|insertAdjacentHTML|document\s*\.\s*write|eval\s*\(|new\s+Function\s*\()`)
	match := forbidden.Find(source)
	if match == nil {
		t.Fatal("test source does not contain a forbidden JavaScript sink")
	}
	location := sourceLine(source, bytes.Index(source, match))
	if location != 2 {
		t.Fatalf("sink diagnostic line = %d, want 2", location)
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
					return fmt.Errorf("%s is nested below the one-level scoped JavaScript directory", name)
				}
			} else {
				return fmt.Errorf("%s is outside the JavaScript files allowed by AI.md", name)
			}
		}
		if limit == 0 {
			return fmt.Errorf("%s has no documented JavaScript budget", name)
		}
		lines := javascriptCodeLineCount(string(data))
		if lines > limit {
			return fmt.Errorf("%s:%d exceeds AI.md's JavaScript file budget: %d non-blank, non-comment lines, maximum %d", name, javascriptCodeLineAtCount(string(data), limit+1), lines, limit)
		}
		if sharedLimit > 0 && lines > sharedLimit {
			features, err := javascriptProjectFeatureSections(string(data))
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			idea, err := os.ReadFile(filepath.Join(projectRoot(t), "IDEA.md"))
			if err != nil {
				return err
			}
			sharedLines := lines
			for feature, section := range features {
				featureLines := javascriptCodeLineCount(section)
				sharedLines -= featureLines
				if featureLines == 0 {
					t.Errorf("%s project feature %q contains no JavaScript", name, feature)
				}
				if !strings.Contains(string(idea), feature) || !strings.Contains(string(idea), "`static/js/app.js`") {
					t.Errorf("%s project feature %q has no matching IDEA.md JavaScript feature row", name, feature)
				}
			}
			if sharedLines <= sharedLimit {
				return nil
			}
			return fmt.Errorf("%s:%d exceeds AI.md's shared app.js budget: %d shared-feature lines, maximum %d", name, javascriptCodeLineAtCount(string(data), sharedLimit+1), sharedLines, sharedLimit)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func javascriptProjectFeatureSections(source string) (map[string]string, error) {
	sections := make(map[string]string)
	var feature string
	var section strings.Builder
	for lineNumber, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "// Project feature: ") {
			if feature != "" {
				return nil, fmt.Errorf("nested project feature section at line %d", lineNumber+1)
			}
			feature = strings.TrimSpace(strings.TrimPrefix(trimmed, "// Project feature: "))
			if feature == "" {
				return nil, fmt.Errorf("unnamed project feature section at line %d", lineNumber+1)
			}
			if _, exists := sections[feature]; exists {
				return nil, fmt.Errorf("duplicate project feature section %q", feature)
			}
			section.Reset()
			continue
		}
		if strings.HasPrefix(trimmed, "// End project feature: ") {
			endFeature := strings.TrimSpace(strings.TrimPrefix(trimmed, "// End project feature: "))
			if feature == "" || endFeature != feature {
				return nil, fmt.Errorf("unmatched project feature end marker %q at line %d", endFeature, lineNumber+1)
			}
			sections[feature] = section.String()
			feature = ""
			section.Reset()
			continue
		}
		if feature != "" {
			section.WriteString(line)
			section.WriteByte('\n')
		}
	}
	if feature != "" {
		return nil, fmt.Errorf("project feature section %q has no end marker", feature)
	}
	return sections, nil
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
			return fmt.Errorf("project stylesheet %s:1 is outside the documented file list", name)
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
				return fmt.Errorf("%s:%d contains forbidden %s %q", name, sourceLine(data, match[0]), label, data[match[0]:match[1]])
			}
		}
		for _, indices := range scriptElement.FindAllSubmatchIndex(data, -1) {
			attributes := strings.ToLower(string(data[indices[2]:indices[3]]))
			body := strings.TrimSpace(string(data[indices[4]:indices[5]]))
			if regexp.MustCompile(`\bsrc\s*=`).MatchString(attributes) || body == "" {
				continue
			}
			if !jsonScriptType.MatchString(attributes) {
				return fmt.Errorf("%s:%d contains executable inline script markup", name, sourceLine(data, indices[0]))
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
			t.Errorf("%s is missing URL-list layout rule %q", cssSourceLocation("static/css/components.css", styles, rule), rule)
		}
	}
	forbidden := ".stats-grid, .feature-list, .node-list"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s: URL lists still share the generic grid layout", cssSourceLocation("static/css/components.css", styles, forbidden))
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
			t.Errorf("%s is missing long-value scroll-box rule %q", cssSourceLocation("static/css/components.css", styles, rule), rule)
		}
	}
	for _, forbidden := range []string{".copy-value { display: flex", ".copy-value { flex-wrap:", ".copy-value { overflow-wrap:"} {
		if strings.Contains(string(styles), forbidden) {
			t.Errorf("%s still allows copyable long values to wrap through %q", cssSourceLocation("static/css/components.css", styles, forbidden), forbidden)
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
			t.Errorf("%s is missing canonical button rule %q", cssSourceLocation("static/css/components.css", styles, rule), rule)
		}
	}
	for _, forbidden := range []string{".btn:hover { box-shadow:", ".btn-sm { min-height:", ".btn-lg { min-height:", ".btn-xl { min-height:"} {
		if strings.Contains(string(styles), forbidden) {
			t.Errorf("%s contains non-canonical button rule %q", cssSourceLocation("static/css/components.css", styles, forbidden), forbidden)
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
			t.Errorf("%s is missing theme icon property rule %q", cssSourceLocation("static/css/components.css", styles, rule), rule)
		}
	}
	forbidden := ".theme-button .icon"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s: theme button styles the shared icon through a cross-component selector", cssSourceLocation("static/css/components.css", styles, forbidden))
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
			t.Errorf("%s is missing feature-list layout rule %q", cssSourceLocation("static/css/components.css", styles, rule), rule)
		}
	}
	forbidden := ".stats-grid, .feature-list { display: grid;"
	if strings.Contains(string(styles), forbidden) {
		t.Fatalf("%s: feature lists still use the generic grid layout", cssSourceLocation("static/css/components.css", styles, forbidden))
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
			t.Errorf("framework or compiled-component class %q was included in the documented CSS catalog", className)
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
				if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) {
					return cssCatalogParseError(stylesheet, data, parser.Offset(), err)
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
		t.Errorf("stylesheet class .%s is absent from the shared AI.md catalog and IDEA.md UI component table: %s", className, strings.Join(unknown[className], "; "))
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
		t.Errorf("template class .%s has no project stylesheet rule (%s)", className, strings.Join(templates, ", "))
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
					return fmt.Errorf("%s:%d uses forbidden button color class .%s", name, line, className)
				}
			}
			if hasButton && hasFeature {
				return fmt.Errorf("%s:%d puts a feature state class on a button", name, line)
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
		t.Errorf("%s uses custom property %s outside the CSS contract", strings.Join(files, ", "), property)
	}
	projectProperties := documentedCSSCustomProperties("", string(idea))
	for property, locations := range unusedCSSComponentProperties(definitions, references, projectProperties) {
		t.Errorf("%s defines component or project property %s without using it", strings.Join(locations, ", "), property)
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
			t.Fatalf("component gallery does not define %s", field)
		}
		sizePattern := regexp.MustCompile(`"([a-z]+)"`)
		sizes := sizePattern.FindAllSubmatchIndex(componentSource[match[2]:match[3]], -1)
		if len(sizes) == 0 {
			t.Fatalf("src/server/debug_components.go:%d component gallery %s is empty", sourceLine(componentSource, match[0]), field)
		}
		for _, size := range sizes {
			line := sourceLine(componentSource, match[2]+size[0])
			className := block + "-" + string(componentSource[match[2]+size[2]:match[2]+size[3]])
			if !allowed[className] {
				t.Errorf("src/server/debug_components.go:%d component gallery emits undocumented size class .%s", line, className)
			}
			if !styled[className] {
				t.Errorf("src/server/debug_components.go:%d component gallery size class .%s has no stylesheet rule", line, className)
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
		if len(classLocations) == 0 {
			t.Errorf("dynamic template class .%s has no source location inventory", className)
			continue
		}
		if !allowed[className] {
			t.Error(dynamicClassDiagnostic(classLocations, fmt.Sprintf("dynamic template class .%s is absent from AI.md and IDEA.md", className)))
		}
		if !styled[className] {
			t.Error(dynamicClassDiagnostic(classLocations, fmt.Sprintf("no project stylesheet rule styles dynamic template class .%s", className)))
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
					return fmt.Errorf("%s:%d has unreviewed dynamic class expression %s", name, line, action)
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
		for _, match := range propertyName.FindAllStringSubmatchIndex(string(data), -1) {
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
		t.Errorf("%s uses stylesheet custom property %s outside the AI.md and IDEA.md contract", strings.Join(files, ", "), property)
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
	return strings.HasPrefix(stylesheet, "static/css/vendor/") || path.Base(stylesheet) == "swagger-theme.css" || path.Base(stylesheet) == "graphql-theme.css"
}
