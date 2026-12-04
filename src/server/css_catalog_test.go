package server

import (
	"bytes"
	"errors"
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

func TestURLNodeListsUseResponsiveFlexLayout(t *testing.T) {
	styles, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{
		".node-list { display: flex; flex-direction: column; gap: var(--space-2); margin-block: 0; padding-inline: 0; list-style: none; }",
		".node-item { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }",
		".node-list .code-block { flex: 1; min-width: 0; }",
	} {
		if !strings.Contains(string(styles), rule) {
			t.Errorf("stylesheet is missing URL-list layout rule %q", rule)
		}
	}
	if strings.Contains(string(styles), ".stats-grid, .feature-list, .node-list") {
		t.Fatal("URL lists still share the generic grid layout")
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
			t.Errorf("stylesheet is missing feature-list layout rule %q", rule)
		}
	}
	if strings.Contains(string(styles), ".stats-grid, .feature-list { display: grid;") {
		t.Fatal("feature lists still use the generic grid layout")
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
					return err
				}
				break
			}
			if grammar != css.BeginRulesetGrammar {
				continue
			}
			selector := strings.TrimSpace(string(value) + cssTokensString(parser.Values()))
			for _, match := range cssClassName.FindAllStringSubmatch(selector, -1) {
				className := match[1]
				if !allowed[className] && !strings.HasPrefix(className, "page-") {
					unknown[className] = append(unknown[className], stylesheet+": "+selector)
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
