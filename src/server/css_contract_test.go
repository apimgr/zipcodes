package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/theme"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

func TestEmbeddedStylesheetsMeetArchitectureConstraints(t *testing.T) {
	checkCSSLayerAndForbiddenPatterns(t)
	focusVisibleRules := make([]string, 0, 1)
	focusVisibleRingFound := false
	err := fs.WalkDir(staticFiles, "static/css", func(stylesheet string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(stylesheet) != ".css" {
			return nil
		}
		data, err := staticFiles.ReadFile(stylesheet)
		if err != nil {
			return err
		}
		if offset := cssTemplateActionOffset(data); offset >= 0 {
			t.Errorf("%s:%d contains a template action in a plain CSS file", stylesheet, sourceLine(data, offset))
			return nil
		}
		if path.Base(stylesheet) == "common.css" {
			for _, violation := range cssMediaBehaviorViolations(data) {
				t.Errorf("%s:%d %s", stylesheet, violation.line, violation.message)
			}
		}
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		layer := ""
		layerParents := make([]string, 0, 4)
		printOverride := false
		printParents := make([]bool, 0, 4)
		importantOverride := false
		importantParents := make([]bool, 0, 4)
		selectors := make([]string, 0, 2)
		for {
			grammar, _, value := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) {
					return fmt.Errorf("%s:%d CSS parse error: %w", stylesheet, sourceLine(data, parser.Offset()), err)
				}
				break
			}
			switch grammar {
			case css.BeginAtRuleGrammar:
				layerParents = append(layerParents, layer)
				atRule := strings.ToLower(strings.TrimSpace(string(value)) + cssTokensString(parser.Values()))
				printParents = append(printParents, printOverride)
				importantParents = append(importantParents, importantOverride)
				printMedia, reducedMotionMedia := cssImportantOverrideMedia(atRule)
				if printMedia {
					printOverride = true
				}
				if printMedia || reducedMotionMedia {
					importantOverride = true
				}
				if strings.HasPrefix(atRule, "@layer ") {
					layer = strings.TrimSpace(strings.TrimPrefix(atRule, "@layer "))
				}
			case css.EndAtRuleGrammar:
				if len(layerParents) > 0 {
					layer = layerParents[len(layerParents)-1]
					layerParents = layerParents[:len(layerParents)-1]
				}
				if len(printParents) > 0 {
					printOverride = printParents[len(printParents)-1]
					printParents = printParents[:len(printParents)-1]
				}
				if len(importantParents) > 0 {
					importantOverride = importantParents[len(importantParents)-1]
					importantParents = importantParents[:len(importantParents)-1]
				}
			case css.BeginRulesetGrammar:
				selector := strings.TrimSpace(string(value) + cssTokensString(parser.Values()))
				checkCSSRuleset(t, stylesheet, data, parser.Offset(), layer, selector)
				if strings.Contains(selector, ":focus-visible") {
					location := fmt.Sprintf("%s:%d", stylesheet, sourceLine(data, parser.Offset()))
					if isSharedCSSFocusVisibleRule(layer, selector) {
						focusVisibleRules = append(focusVisibleRules, location)
					}
				}
				selectors = append(selectors, selector)
			case css.EndRulesetGrammar:
				if len(selectors) > 0 {
					selectors = selectors[:len(selectors)-1]
				}
			case css.DeclarationGrammar, css.CustomPropertyGrammar:
				checkCSSDeclaration(t, stylesheet, data, parser, layer, printOverride, importantOverride, selectors, value)
				if layer == "base" && len(selectors) > 0 && selectors[len(selectors)-1] == ":focus-visible" && strings.TrimSpace(string(value)) == "box-shadow" && strings.TrimSpace(cssTokensString(parser.Values())) == "var(--focus-ring)" {
					focusVisibleRingFound = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("parse embedded stylesheets: %v", err)
	}
	if len(focusVisibleRules) != 1 {
		t.Errorf("base :focus-visible rule at %s: found %d rules, want exactly one", strings.Join(focusVisibleRules, ", "), len(focusVisibleRules))
	}
	if !focusVisibleRingFound {
		t.Error("base :focus-visible rule must draw the shared --focus-ring token")
	}
}

type cssMediaDeclaration struct {
	query    string
	layer    string
	selector string
	property string
	value    string
	line     int
}

type cssMediaFrame struct {
	query string
	layer string
}

type cssMediaViolation struct {
	line    int
	message string
}

func cssMediaBehaviorViolations(source []byte) []cssMediaViolation {
	parser := css.NewParser(parse.NewInput(bytes.NewReader(source)), false)
	frames := make([]cssMediaFrame, 0, 4)
	rules := make([]cssMediaDeclaration, 0, 16)
	selectors := make([]string, 0, 2)
	layer := ""
	query := ""
	mediaLines := map[string]int{}
	for {
		grammar, _, value := parser.Next()
		if grammar == css.ErrorGrammar {
			break
		}
		switch grammar {
		case css.BeginAtRuleGrammar:
			frames = append(frames, cssMediaFrame{query: query, layer: layer})
			atRule := strings.ToLower(strings.TrimSpace(string(value) + cssTokensString(parser.Values())))
			if strings.HasPrefix(atRule, "@layer ") {
				layer = strings.TrimSpace(strings.TrimPrefix(atRule, "@layer "))
			}
			if printOverride, reducedMotionOverride := cssImportantOverrideMedia(atRule); printOverride || reducedMotionOverride {
				if printOverride {
					query = "@media print"
				} else {
					query = "@media (prefers-reduced-motion: reduce)"
				}
				mediaLines[query] = sourceLine(source, parser.Offset())
			} else if cssMediaQueryMatches(atRule, "@media (forced-colors: active)") {
				query = "@media (forced-colors: active)"
				mediaLines[query] = sourceLine(source, parser.Offset())
			} else if cssMediaQueryMatches(atRule, "@media (prefers-contrast: more)") {
				query = "@media (prefers-contrast: more)"
				mediaLines[query] = sourceLine(source, parser.Offset())
			}
		case css.EndAtRuleGrammar:
			if len(frames) > 0 {
				frame := frames[len(frames)-1]
				frames = frames[:len(frames)-1]
				query, layer = frame.query, frame.layer
			}
		case css.BeginRulesetGrammar:
			selectors = append(selectors, strings.TrimSpace(string(value)+cssTokensString(parser.Values())))
		case css.EndRulesetGrammar:
			if len(selectors) > 0 {
				selectors = selectors[:len(selectors)-1]
			}
		case css.DeclarationGrammar, css.CustomPropertyGrammar:
			if query == "" || len(selectors) == 0 {
				continue
			}
			rules = append(rules, cssMediaDeclaration{
				query:    query,
				layer:    layer,
				selector: selectors[len(selectors)-1],
				property: strings.ToLower(strings.TrimSpace(string(value))),
				value:    strings.ToLower(strings.TrimSpace(cssTokensString(parser.Values()))),
				line:     sourceLine(source, parser.Offset()),
			})
		}
	}

	var violations []cssMediaViolation
	reducedQuery := "@media (prefers-reduced-motion: reduce)"
	printQuery := "@media print"
	reducedLine := mediaLines[reducedQuery]
	printLine := mediaLines[printQuery]
	if reducedLine == 0 {
		reducedLine = 1
	}
	if printLine == 0 {
		printLine = 1
	}
	if !hasCSSMediaDeclaration(rules, reducedQuery, "utilities", "*", "animation", "none") ||
		!hasCSSMediaDeclaration(rules, reducedQuery, "utilities", "*", "transition", "none") {
		violations = append(violations, cssMediaViolation{line: reducedLine, message: "reduced-motion utilities must remove animation and transition for every element"})
	}
	if !hasCSSMediaDeclaration(rules, reducedQuery, "utilities", "*", "scroll-behavior", "auto") {
		violations = append(violations, cssMediaViolation{line: reducedLine, message: "reduced-motion utilities must set scroll-behavior to auto"})
	}
	if !hasCSSMediaDeclaration(rules, printQuery, "utilities", "body", "background", "white") ||
		!hasCSSMediaDeclaration(rules, printQuery, "utilities", "body", "color", "black") {
		violations = append(violations, cssMediaViolation{line: printLine, message: "print utilities must use a white background and black text"})
	}
	for _, selector := range []string{".site-header", ".nav-panel", ".nav-overlay", ".toast-container", ".banner-dock", ".cookie-banner", ".site-banner", ".update-banner"} {
		if !hasCSSMediaDeclaration(rules, printQuery, "utilities", selector, "display", "none") {
			violations = append(violations, cssMediaViolation{line: printLine, message: "print utilities must hide " + selector})
		}
	}
	if !hasCSSMediaDeclarationContaining(rules, printQuery, "utilities", "a[href]::after", "content", "attr(href)") {
		violations = append(violations, cssMediaViolation{line: printLine, message: "print utilities must show link URLs"})
	}
	forcedColorsQuery := "@media (forced-colors: active)"
	forcedColorsLine := mediaLines[forcedColorsQuery]
	if forcedColorsLine == 0 {
		forcedColorsLine = 1
	}
	for _, selector := range []string{".input", ".btn", ".tile", ".toggle-track"} {
		if !hasCSSMediaDeclaration(rules, forcedColorsQuery, "components", selector, "border-color", "canvastext") {
			violations = append(violations, cssMediaViolation{line: forcedColorsLine, message: "forced-colors components must preserve the " + selector + " border with CanvasText"})
		}
	}
	if !hasCSSMediaDeclarationContaining(rules, forcedColorsQuery, "components", ":focus-visible", "outline", "highlight") {
		violations = append(violations, cssMediaViolation{line: forcedColorsLine, message: "forced-colors components must preserve focus rings with Highlight"})
	}
	contrastQuery := "@media (prefers-contrast: more)"
	contrastLine := mediaLines[contrastQuery]
	if contrastLine == 0 {
		contrastLine = 1
	}
	for _, selector := range []string{".input", ".btn", ".tile", ".toggle-track"} {
		if !hasCSSMediaDeclaration(rules, contrastQuery, "components", selector, "border-color", "var(--color-text)") {
			violations = append(violations, cssMediaViolation{line: contrastLine, message: "high-contrast components must raise the " + selector + " border to --color-text"})
		}
	}
	return violations
}

func cssMediaQueryMatches(atRule, want string) bool {
	normalize := func(value string) string {
		return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(value))), "")
	}
	return normalize(atRule) == normalize(want)
}

func hasCSSMediaDeclaration(rules []cssMediaDeclaration, query, layer, selector, property, value string) bool {
	for _, rule := range rules {
		if rule.query == query && rule.layer == layer && rule.property == property && rule.value == value && cssSelectorListContains(rule.selector, selector) {
			return true
		}
	}
	return false
}

func hasCSSMediaDeclarationContaining(rules []cssMediaDeclaration, query, layer, selector, property, value string) bool {
	for _, rule := range rules {
		if rule.query == query && rule.layer == layer && rule.property == property && strings.Contains(rule.value, value) && cssSelectorListContains(rule.selector, selector) {
			return true
		}
	}
	return false
}

func cssSelectorListContains(selectorList, want string) bool {
	for _, selector := range strings.Split(selectorList, ",") {
		if strings.TrimSpace(selector) == want {
			return true
		}
	}
	return false
}

func TestCSSMediaBehaviorRequirements(t *testing.T) {
	valid := `@layer utilities {
@media (prefers-reduced-motion: reduce) {
  *, *::before, *::after { scroll-behavior: auto; animation: none; transition: none; }
}
@media print {
  body { background: white; color: black; }
  .site-header, .nav-panel, .nav-overlay, .toast-container, .banner-dock, .cookie-banner, .site-banner, .update-banner { display: none; }
  a[href]::after { content: " (" attr(href) ")"; }
}
}
@layer components {
@media (forced-colors: active) {
  .input, .btn, .tile, .toggle-track { border-color: CanvasText; }
  :focus-visible { outline: var(--border-width) solid Highlight; }
}
@media (prefers-contrast: more) {
  .input, .btn, .tile, .toggle-track { border-color: var(--color-text); }
}
}
}`
	if violations := cssMediaBehaviorViolations([]byte(valid)); len(violations) != 0 {
		t.Fatalf("valid motion and print rules were rejected: %+v", violations)
	}

	for _, test := range []struct {
		name    string
		badCSS  string
		message string
	}{
		{
			name:    "reduced motion",
			badCSS:  strings.Replace(valid, "animation: none", "animation: running", 1),
			message: "reduced-motion utilities must remove animation and transition",
		},
		{
			name:    "print colors",
			badCSS:  strings.Replace(valid, "background: white", "background: var(--color-bg)", 1),
			message: "print utilities must use a white background and black text",
		},
		{
			name:    "print toasts",
			badCSS:  strings.Replace(valid, ".nav-overlay, .toast-container,", ".nav-overlay,", 1),
			message: "print utilities must hide .toast-container",
		},
		{
			name:    "print link URLs",
			badCSS:  strings.Replace(valid, `content: " (" attr(href) ")"`, "content: none", 1),
			message: "print utilities must show link URLs",
		},
		{
			name:    "forced-colors control border",
			badCSS:  strings.Replace(valid, ".input, .btn, .tile, .toggle-track { border-color: CanvasText; }", ".input, .btn, .tile { border-color: CanvasText; }", 1),
			message: "forced-colors components must preserve the .toggle-track border with CanvasText",
		},
		{
			name:    "forced-colors focus ring",
			badCSS:  strings.Replace(valid, "outline: var(--border-width) solid Highlight", "outline: none", 1),
			message: "forced-colors components must preserve focus rings with Highlight",
		},
		{
			name:    "high-contrast control border",
			badCSS:  strings.Replace(valid, ".input, .btn, .tile, .toggle-track { border-color: var(--color-text); }", ".input, .btn, .tile { border-color: var(--color-text); }", 1),
			message: "high-contrast components must raise the .toggle-track border to --color-text",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			violations := cssMediaBehaviorViolations([]byte(test.badCSS))
			for _, violation := range violations {
				if strings.Contains(violation.message, test.message) {
					return
				}
			}
			t.Fatalf("CSS media contract did not report %q: %+v", test.message, violations)
		})
	}
}

func isSharedCSSFocusVisibleRule(layer, selector string) bool {
	return layer == "base" && selector == ":focus-visible"
}

func TestCSSSharedFocusVisibleRuleClassification(t *testing.T) {
	for _, test := range []struct {
		layer    string
		selector string
		want     bool
	}{
		{layer: "base", selector: ":focus-visible", want: true},
		{layer: "components", selector: ":focus-visible"},
		{layer: "components", selector: ".toggle input:focus-visible + .toggle-track"},
		{layer: "base", selector: ".button:focus-visible"},
	} {
		if got := isSharedCSSFocusVisibleRule(test.layer, test.selector); got != test.want {
			t.Errorf("isSharedCSSFocusVisibleRule(%q, %q) = %t, want %t", test.layer, test.selector, got, test.want)
		}
	}
}

func TestCSSHandwrittenStylesheetAllowlist(t *testing.T) {
	for _, stylesheet := range []string{
		"static/css/common.css",
		"static/css/components.css",
		"static/css/public.css",
		"static/css/admin.css",
	} {
		if !allowedHandwrittenStylesheet(stylesheet) {
			t.Errorf("allowed stylesheet %q was rejected", stylesheet)
		}
	}
	for _, stylesheet := range []string{
		"static/css/runtime.css",
		"static/css/swagger-theme.css",
		"static/css/graphql-theme.css",
		"static/css/extra.css",
		"static/css/vendor/library.css",
	} {
		if allowedHandwrittenStylesheet(stylesheet) {
			t.Errorf("unapproved stylesheet %q was accepted", stylesheet)
		}
	}
}

func allowedHandwrittenStylesheet(name string) bool {
	if path.Dir(name) != "static/css" {
		return false
	}
	switch path.Base(name) {
	case "common.css", "components.css", "public.css", "admin.css":
		return true
	default:
		return false
	}
}

func TestCSSImportantOverridesRequireExactMediaQueries(t *testing.T) {
	for _, test := range []struct {
		atRule           string
		printOverride    bool
		importantAllowed bool
	}{
		{atRule: "@media print", printOverride: true, importantAllowed: true},
		{atRule: "@media (prefers-reduced-motion: reduce)", importantAllowed: true},
		{atRule: "@media (min-width: 40rem) and (prefers-reduced-motion: reduce)"},
		{atRule: "@media (prefers-reduced-motion: no-preference)"},
		{atRule: "@media not-print"},
		{atRule: "@media screen and (min-width: 40rem)"},
	} {
		printOverride, reducedMotionOverride := cssImportantOverrideMedia(test.atRule)
		importantAllowed := printOverride || reducedMotionOverride
		if printOverride != test.printOverride || importantAllowed != test.importantAllowed {
			t.Errorf("cssImportantOverrideMedia(%q) = (%t, %t), want (%t, %t)", test.atRule, printOverride, importantAllowed, test.printOverride, test.importantAllowed)
		}
	}
}

func TestCSSFlatControlsRejectPaletteColoredGlowShadows(t *testing.T) {
	tests := []struct {
		selector string
		value    string
		want     bool
	}{
		{selector: ".btn:hover", value: "0 2px 12px var(--color-primary)", want: true},
		{selector: ".section-card", value: "0 2px 12px var(--color-error-text)", want: true},
		{selector: ".btn:focus-visible", value: "0 0 0 3px var(--color-primary)"},
		{selector: ".btn:active", value: "inset 0 0 0 1px var(--color-primary)"},
		{selector: ".section-card", value: "var(--shadow-md)"},
		{selector: ".toast", value: "0 2px 12px var(--color-primary)"},
	}
	for _, test := range tests {
		if got := cssFlatControlGlowShadow(test.selector, test.value); got != test.want {
			t.Errorf("cssFlatControlGlowShadow(%q, %q) = %t, want %t", test.selector, test.value, got, test.want)
		}
	}
}

func TestCSSRejectsElementMovementInHoverOrFocusRules(t *testing.T) {
	for _, test := range []struct {
		property string
		selector string
		want     bool
	}{
		{property: "transform", selector: ".btn:hover", want: true},
		{property: "-webkit-transform", selector: ".btn:hover", want: true},
		{property: "translate", selector: ".btn:focus-visible", want: true},
		{property: "top", selector: ".btn:hover", want: true},
		{property: "inset-block-start", selector: ".btn:focus-visible", want: true},
		{property: "margin-block", selector: ".btn:hover", want: true},
		{property: "margin-inline-end", selector: ".btn:focus-visible", want: true},
		{property: "margin-top", selector: ".btn:hover", want: true},
		{property: "margin-left", selector: ".btn:focus-visible", want: true},
		{property: "transform", selector: ".panel"},
		{property: "translate", selector: ".panel:hover", want: true},
		{property: "bottom", selector: ".panel"},
		{property: "scale", selector: ".btn:hover"},
	} {
		if got := cssMovesElementOnHoverOrFocus(test.property, test.selector); got != test.want {
			t.Errorf("cssMovesElementOnHoverOrFocus(%q, %q) = %t, want %t", test.property, test.selector, got, test.want)
		}
	}
}

func cssImportantOverrideMedia(atRule string) (printOverride, reducedMotionOverride bool) {
	normalized := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(atRule))), "")
	switch normalized {
	case "@mediaprint":
		return true, false
	case "@media(prefers-reduced-motion:reduce)":
		return false, true
	default:
		return false, false
	}
}

func TestCSSRejectsTemplateActions(t *testing.T) {
	source := []byte(".valid { color: var(--color-text); }\n{{.Dark.Primary}}\n")
	offset := cssTemplateActionOffset(source)
	if offset < 0 {
		t.Fatal("CSS template action was not detected")
	}
	if line := sourceLine(source, offset); line != 2 {
		t.Fatalf("CSS template action line = %d, want 2", line)
	}
	if cssTemplateActionOffset([]byte(".valid { color: var(--color-text); }\n")) >= 0 {
		t.Fatal("plain CSS was reported as containing a template action")
	}
}

func cssTemplateActionOffset(source []byte) int {
	return bytes.Index(source, []byte("{{"))
}

func TestThemeColorPairsMeetContrastRequirements(t *testing.T) {
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	themes := []struct {
		name     string
		selector string
	}{
		{name: "dark", selector: ":root"},
		{name: "light", selector: "html.theme-light, .gallery-preview.theme-light"},
	}
	pairs := []struct {
		foreground string
		background string
		base       string
		minimum    float64
	}{
		{foreground: "--color-text", background: "--color-bg", minimum: 4.5},
		{foreground: "--color-text", background: "--color-bg-secondary", minimum: 4.5},
		{foreground: "--color-text", background: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-text", background: "--color-bg-hover", minimum: 4.5},
		{foreground: "--color-text", background: "--color-bg-active", minimum: 4.5},
		{foreground: "--color-text", background: "--color-code-bg", base: "--color-bg", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-bg", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-bg-secondary", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-bg-hover", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-bg-active", minimum: 4.5},
		{foreground: "--color-muted", background: "--color-code-bg", base: "--color-bg", minimum: 4.5},
		{foreground: "--color-primary", background: "--color-bg", minimum: 4.5},
		{foreground: "--color-primary", background: "--color-bg-secondary", minimum: 4.5},
		{foreground: "--color-primary", background: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-primary", background: "--color-bg-hover", minimum: 4.5},
		{foreground: "--color-on-primary", background: "--color-primary", minimum: 4.5},
		{foreground: "--color-on-error", background: "--color-error", minimum: 4.5},
		{foreground: "--color-success-text", background: "--color-success-bg", base: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-error-text", background: "--color-error-bg", base: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-warning-text", background: "--color-warning-bg", base: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-info-text", background: "--color-info-bg", base: "--color-bg-card", minimum: 4.5},
		{foreground: "--color-border-strong", background: "--color-bg", minimum: 3},
		{foreground: "--color-border-strong", background: "--color-bg-card", minimum: 3},
		{foreground: "--color-primary", background: "--color-bg", minimum: 3},
	}
	for _, theme := range themes {
		variables, err := cssThemeVariables(string(common), theme.selector)
		if err != nil {
			t.Fatalf("read %s theme CSS tokens: %v", theme.name, err)
		}
		for _, pair := range pairs {
			foreground, err := resolveThemeColor(variables, pair.foreground, "", make(map[string]bool))
			if err != nil {
				t.Errorf("static/css/common.css:%d %s theme foreground %s: %v", cssPropertyLine(common, pair.foreground), theme.name, pair.foreground, err)
				continue
			}
			background, err := resolveThemeColor(variables, pair.background, pair.base, make(map[string]bool))
			if err != nil {
				t.Errorf("static/css/common.css:%d %s theme background %s: %v", cssPropertyLine(common, pair.background), theme.name, pair.background, err)
				continue
			}
			if ratio := cssContrastRatio(foreground, background); ratio < pair.minimum {
				line := cssPropertyLine(common, pair.foreground)
				t.Errorf("static/css/common.css:%d %s theme contrast %s on %s is %.2f:1, want at least %.1f:1", line, theme.name, pair.foreground, pair.background, ratio, pair.minimum)
			}
		}
	}
}

func cssPropertyLine(source []byte, property string) int {
	match := regexp.MustCompile(regexp.QuoteMeta(property) + `\s*:`).FindIndex(source)
	if match == nil {
		return 1
	}
	return sourceLine(source, match[0])
}

func TestSharedCSSThemeColorsMirrorGoPalette(t *testing.T) {
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	palettes := []struct {
		name     string
		selector string
		palette  theme.ThemePalette
	}{
		{name: "dark", selector: ":root", palette: theme.ThemePaletteDark},
		{name: "light", selector: "html.theme-light, .gallery-preview.theme-light", palette: theme.ThemePaletteLight},
	}
	for _, item := range palettes {
		variables, err := cssThemeVariables(string(common), item.selector)
		if err != nil {
			t.Fatalf("read %s theme CSS tokens: %v", item.name, err)
		}
		roles := map[string]string{
			"--color-bg":           item.palette.Background,
			"--color-text":         item.palette.Foreground,
			"--color-primary":      item.palette.Primary,
			"--color-secondary":    item.palette.Secondary,
			"--color-accent":       item.palette.Accent,
			"--color-success":      item.palette.Success,
			"--color-warning":      item.palette.Warning,
			"--color-error":        item.palette.Error,
			"--color-info":         item.palette.Info,
			"--color-bg-card":      item.palette.Surface,
			"--color-bg-secondary": item.palette.SurfaceAlt,
			"--color-border":       item.palette.Border,
			"--color-muted":        item.palette.Muted,
		}
		for property, expected := range roles {
			if got := strings.ToLower(variables[property]); got != strings.ToLower(expected) {
				t.Errorf("static/css/common.css:%d %s theme %s = %q, want Go palette value %q", cssPropertyLine(common, property), item.name, property, got, expected)
			}
		}
	}
}

var cssThemeToken = regexp.MustCompile(`(--[a-z][a-z0-9-]*)\s*:\s*([^;]+);`)
var cssVarAlias = regexp.MustCompile(`^var\(\s*(--[a-z][a-z0-9-]*)(?:\s*,\s*([^)]*))?\s*\)$`)

func cssThemeVariables(stylesheet, selector string) (map[string]string, error) {
	start := strings.Index(stylesheet, selector+" {")
	if start < 0 {
		return nil, fmt.Errorf("selector %q is missing", selector)
	}
	start = strings.IndexByte(stylesheet[start:], '{') + start + 1
	depth := 1
	end := start
	for ; end < len(stylesheet) && depth > 0; end++ {
		switch stylesheet[end] {
		case '{':
			depth++
		case '}':
			depth--
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("selector %q has an unclosed block", selector)
	}
	variables := make(map[string]string)
	for _, match := range cssThemeToken.FindAllStringSubmatch(stylesheet[start:end-1], -1) {
		variables[match[1]] = strings.TrimSpace(match[2])
	}
	return variables, nil
}

type cssRGB struct {
	r float64
	g float64
	b float64
}

func resolveThemeColor(variables map[string]string, name, base string, seen map[string]bool) (cssRGB, error) {
	if seen[name] {
		return cssRGB{}, fmt.Errorf("custom-property alias cycle at %s", name)
	}
	value, ok := variables[name]
	if !ok {
		return cssRGB{}, fmt.Errorf("custom property %s is undefined", name)
	}
	seen[name] = true
	defer delete(seen, name)
	if alias := cssVarAlias.FindStringSubmatch(value); alias != nil {
		if _, exists := variables[alias[1]]; exists {
			return resolveThemeColor(variables, alias[1], base, seen)
		}
		if alias[2] != "" {
			return parseThemeColor(variables, alias[2], base, seen)
		}
		return cssRGB{}, fmt.Errorf("custom property %s references undefined %s", name, alias[1])
	}
	return parseThemeColor(variables, value, base, seen)
}

func parseThemeColor(variables map[string]string, value, base string, seen map[string]bool) (cssRGB, error) {
	value = strings.TrimSpace(value)
	if alias := cssVarAlias.FindStringSubmatch(value); alias != nil {
		if _, exists := variables[alias[1]]; exists {
			return resolveThemeColor(variables, alias[1], base, seen)
		}
		if alias[2] != "" {
			return parseThemeColor(variables, alias[2], base, seen)
		}
		return cssRGB{}, fmt.Errorf("references undefined %s", alias[1])
	}
	if strings.HasPrefix(value, "#") {
		return parseThemeHex(value)
	}
	if strings.HasPrefix(strings.ToLower(value), "rgb(") && strings.HasSuffix(value, ")") {
		return parseThemeRGB(variables, value[4:len(value)-1], base, seen)
	}
	return cssRGB{}, fmt.Errorf("unsupported color value %q", value)
}

func parseThemeHex(value string) (cssRGB, error) {
	hex := strings.TrimPrefix(value, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return cssRGB{}, fmt.Errorf("unsupported hex color %q", value)
	}
	var channels [3]float64
	for i := range channels {
		channel, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
		if err != nil {
			return cssRGB{}, fmt.Errorf("parse hex color %q: %w", value, err)
		}
		channels[i] = float64(channel)
	}
	return cssRGB{r: channels[0], g: channels[1], b: channels[2]}, nil
}

func parseThemeRGB(variables map[string]string, value, base string, seen map[string]bool) (cssRGB, error) {
	parts := strings.Split(value, "/")
	channels := strings.Fields(strings.ReplaceAll(parts[0], ",", " "))
	alpha := 1.0
	if len(parts) > 1 {
		parsed, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil {
			return cssRGB{}, fmt.Errorf("parse rgb alpha %q: %w", value, err)
		}
		alpha = parsed
	} else if len(channels) == 4 {
		parsed, err := strconv.ParseFloat(channels[3], 64)
		if err != nil {
			return cssRGB{}, fmt.Errorf("parse rgb alpha %q: %w", value, err)
		}
		alpha = parsed
		channels = channels[:3]
	}
	if len(channels) != 3 || alpha < 0 || alpha > 1 {
		return cssRGB{}, fmt.Errorf("unsupported rgb color %q", value)
	}
	var numbers [3]float64
	for i, channel := range channels {
		parsed, err := strconv.ParseFloat(channel, 64)
		if err != nil || parsed < 0 || parsed > 255 {
			return cssRGB{}, fmt.Errorf("unsupported rgb channel %q", channel)
		}
		numbers[i] = parsed
	}
	foreground := cssRGB{r: numbers[0], g: numbers[1], b: numbers[2]}
	if alpha == 1 {
		return foreground, nil
	}
	if base == "" {
		return cssRGB{}, fmt.Errorf("translucent color %q has no compositing base", value)
	}
	background, err := resolveThemeColor(variables, base, "", seen)
	if err != nil {
		return cssRGB{}, err
	}
	return cssRGB{
		r: foreground.r*alpha + background.r*(1-alpha),
		g: foreground.g*alpha + background.g*(1-alpha),
		b: foreground.b*alpha + background.b*(1-alpha),
	}, nil
}

func cssContrastRatio(left, right cssRGB) float64 {
	leftLuminance := cssRelativeLuminance(left)
	rightLuminance := cssRelativeLuminance(right)
	if leftLuminance < rightLuminance {
		leftLuminance, rightLuminance = rightLuminance, leftLuminance
	}
	return (leftLuminance + 0.05) / (rightLuminance + 0.05)
}

func cssRelativeLuminance(color cssRGB) float64 {
	linear := func(channel float64) float64 {
		value := channel / 255
		if value <= 0.04045 {
			return value / 12.92
		}
		return math.Pow((value+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(color.r) + 0.7152*linear(color.g) + 0.0722*linear(color.b)
}

func checkCSSLayerAndForbiddenPatterns(t *testing.T) {
	t.Helper()
	reducedMotionBlocks := 0
	printBlocks := 0
	reducedMotionLocations := make([]string, 0, 1)
	printLocations := make([]string, 0, 1)
	if err := fs.WalkDir(staticFiles, "static/css", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".css" {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		for _, violation := range cssStylesheetHeaderViolations(name, data) {
			t.Errorf("%s:%d %s", name, violation.line, violation.message)
		}
		content := string(data)
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		for {
			grammar, _, value := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) {
					return fmt.Errorf("%s:%d CSS parse error: %w", name, sourceLine(data, parser.Offset()), err)
				}
				break
			}
			if grammar != css.BeginAtRuleGrammar {
				continue
			}
			atRule := strings.TrimSpace(string(value) + cssTokensString(parser.Values()))
			printOverride, reducedMotionOverride := cssImportantOverrideMedia(atRule)
			location := fmt.Sprintf("%s:%d", name, sourceLine(data, parser.Offset()))
			if printOverride {
				printLocations = append(printLocations, location)
			}
			if reducedMotionOverride {
				reducedMotionLocations = append(reducedMotionLocations, location)
			}
		}
		if match := forbiddenCSSVisualPattern.FindStringIndex(content); match != nil {
			t.Errorf("%s:%d contains forbidden CSS %q", name, sourceLine(data, match[0]), strings.TrimSpace(content[match[0]:match[1]]))
		}
		return nil
	}); err != nil {
		t.Fatalf("check CSS layer order and forbidden patterns: %v", err)
	}
	reducedMotionBlocks = len(reducedMotionLocations)
	printBlocks = len(printLocations)
	if reducedMotionBlocks != 1 {
		t.Errorf("reduced-motion CSS rule at %s: found %d blocks, want exactly one", strings.Join(reducedMotionLocations, ", "), reducedMotionBlocks)
	}
	if printBlocks != 1 {
		t.Errorf("print CSS rule at %s: found %d blocks, want exactly one", strings.Join(printLocations, ", "), printBlocks)
	}
}

func cssStylesheetHeaderViolations(name string, source []byte) []cssMediaViolation {
	violations := make([]cssMediaViolation, 0, 2)
	if !allowedHandwrittenStylesheet(name) {
		violations = append(violations, cssMediaViolation{
			line:    1,
			message: "stylesheet filename is outside the documented hand-written file list",
		})
	}
	content := strings.TrimSpace(string(source))
	if path.Base(name) != "common.css" {
		if !strings.HasPrefix(content, "@layer ") {
			violations = append(violations, cssMediaViolation{
				line:    1,
				message: "stylesheet must start with a cascade layer",
			})
		}
		return violations
	}

	order := "@layer reset, tokens, base, components, pages, utilities;"
	if !strings.HasPrefix(content, order) || strings.Count(content, order) != 1 {
		line := 1
		first := strings.Index(string(source), order)
		if first >= 0 {
			second := strings.Index(string(source[first+len(order):]), order)
			if second >= 0 {
				line = sourceLine(source, first+len(order)+second)
			}
		}
		violations = append(violations, cssMediaViolation{
			line:    line,
			message: "common.css must declare the canonical layer order exactly once at the top",
		})
	}
	return violations
}

func TestCSSStylesheetHeaderViolationsIncludeSourceLocation(t *testing.T) {
	order := "@layer reset, tokens, base, components, pages, utilities;"
	for _, test := range []struct {
		name     string
		source   string
		wantLine int
		wantRule string
	}{
		{name: "static/css/nested/public.css", source: "@layer pages {}\n", wantLine: 1, wantRule: "filename"},
		{name: "static/css/public.css", source: ".page {}\n", wantLine: 1, wantRule: "start with a cascade layer"},
		{name: "static/css/common.css", source: order + "\n" + order + "\n", wantLine: 2, wantRule: "exactly once at the top"},
		{name: "static/css/common.css", source: order + "\n@layer base {}\n"},
	} {
		t.Run(test.name+"/"+test.wantRule, func(t *testing.T) {
			violations := cssStylesheetHeaderViolations(test.name, []byte(test.source))
			if test.wantRule == "" {
				if len(violations) != 0 {
					t.Fatalf("cssStylesheetHeaderViolations() = %+v, want no violations", violations)
				}
				return
			}
			if len(violations) != 1 || violations[0].line != test.wantLine || !strings.Contains(violations[0].message, test.wantRule) {
				t.Fatalf("cssStylesheetHeaderViolations() = %+v, want line %d rule %q", violations, test.wantLine, test.wantRule)
			}
		})
	}
}

var cssImportant = regexp.MustCompile(`(?i)!\s*important\b`)
var forbiddenCSSVisualPattern = regexp.MustCompile(`(?i)(?:\b(?:linear|radial|conic)-gradient\s*\(|\btransition\s*:\s*all(?:\s|;|$))`)

func checkCSSDeclaration(t *testing.T, stylesheet string, source []byte, parser *css.Parser, layer string, printOverride, importantOverride bool, selectors []string, property []byte) {
	t.Helper()
	location := fmt.Sprintf("%s:%d", stylesheet, sourceLine(source, parser.Offset()))
	propertyName := strings.ToLower(strings.TrimSpace(string(property)))
	value := cssTokensString(parser.Values())
	if !validCSSPropertyDirection(propertyName, value) {
		if strings.Contains(propertyName, "inline-size") || strings.Contains(propertyName, "block-size") {
			t.Errorf("%s uses forbidden logical sizing property %q; sizing must use width, height, or their min/max forms", location, propertyName)
		} else {
			t.Errorf("%s declares direction-dependent property %q with a physical direction; use its logical form", location, propertyName)
		}
	}
	selector := ""
	if len(selectors) > 0 {
		selector = selectors[len(selectors)-1]
	}
	if cssImportant.MatchString(value) && (layer != "utilities" || !importantOverride) {
		t.Errorf("%s uses !important outside an allowed override (%s %s)", location, selector, propertyName)
	}
	if propertyName == "box-shadow" && cssFlatControlGlowShadow(selector, value) {
		t.Errorf("%s adds a palette-colored glow to a flat control (%s)", location, selector)
	}
	if cssMovesElementOnHoverOrFocus(propertyName, selector) {
		t.Errorf("%s uses %s to move an element in a hover or focus rule (%s)", location, propertyName, selector)
	}
	if layer != "tokens" && tokenBoundProperty(propertyName) && hasUnboundTokenValue(value) &&
		!isAllowedPrintColor(printOverride, value) && !isAllowedCSSDimension(propertyName, selector, value) {
		t.Errorf("%s writes a literal %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && !tokenBoundProperty(propertyName) && hasUnboundCSSDimension(value) &&
		!isAllowedCSSDimension(propertyName, selector, value) {
		t.Errorf("%s writes a literal dimension in %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && hasUnboundCSSDuration(value) {
		t.Errorf("%s writes literal %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && (hasLiteralColor(value) || hasNamedColor(propertyName, value)) && !isAllowedPrintColor(printOverride, value) {
		t.Errorf("%s writes a literal color outside tokens: %s: %s", location, propertyName, value)
	}
}

func cssMovesElementOnHoverOrFocus(propertyName, selector string) bool {
	selector = strings.ToLower(selector)
	if !strings.Contains(selector, ":hover") && !strings.Contains(selector, ":focus") {
		return false
	}
	for _, prefix := range []string{"-webkit-", "-moz-", "-ms-", "-o-"} {
		propertyName = strings.TrimPrefix(propertyName, prefix)
	}
	switch propertyName {
	case "transform", "translate", "top", "right", "bottom", "left", "inset", "inset-block", "inset-block-start", "inset-block-end", "inset-inline", "inset-inline-start", "inset-inline-end", "margin", "margin-top", "margin-right", "margin-bottom", "margin-left", "margin-block", "margin-block-start", "margin-block-end", "margin-inline", "margin-inline-start", "margin-inline-end":
		return true
	default:
		return false
	}
}

func checkCSSRuleset(t *testing.T, stylesheet string, source []byte, offset int, layer, selector string) {
	t.Helper()
	location := fmt.Sprintf("%s:%d", stylesheet, sourceLine(source, offset))
	for _, violation := range cssRulesetViolations(layer, selector) {
		t.Errorf("%s %s", location, violation)
	}
}

func cssRulesetViolations(layer, selector string) []string {
	var violations []string
	if layer == "" {
		violations = append(violations, fmt.Sprintf("has rule outside a cascade layer (selector %q)", selector))
	} else if !validCSSLayer(layer) {
		violations = append(violations, fmt.Sprintf("uses undocumented cascade layer %q (selector %q)", layer, selector))
	}
	if containsCSSIDSelector(selector) {
		violations = append(violations, fmt.Sprintf("uses an ID selector %q", selector))
	}
	if layer == "components" {
		for _, part := range splitCSSSelectorList(selector) {
			part = strings.TrimSpace(part)
			if cssSpecificityExceeds(part, 0, 4, 1) {
				violations = append(violations, fmt.Sprintf("component selector %q exceeds specificity (0,4,1)", part))
			}
			if componentSelectorUsesForeignClass(part) {
				violations = append(violations, fmt.Sprintf("component selector %q styles a class owned by another component", part))
			}
			if bareElementDescendant(part) {
				violations = append(violations, fmt.Sprintf("component selector %q has a bare-element descendant under a foreign component", part))
			}
		}
	}
	return violations
}

func validCSSLayer(layer string) bool {
	switch layer {
	case "reset", "tokens", "base", "components", "pages", "utilities":
		return true
	default:
		return false
	}
}

func cssLayerDeclarationViolations(source []byte, wantedLayer, wantedSelector string, required map[string]string) []cssMediaViolation {
	parser := css.NewParser(parse.NewInput(bytes.NewReader(source)), false)
	layer := ""
	layerStack := make([]string, 0, 4)
	selectors := make([]string, 0, 2)
	found := make(map[string]bool, len(required))
	layerLine := 1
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
				if layer == wantedLayer {
					layerLine = sourceLine(source, parser.Offset())
				}
			}
		case css.EndAtRuleGrammar:
			if len(layerStack) > 0 {
				layer = layerStack[len(layerStack)-1]
				layerStack = layerStack[:len(layerStack)-1]
			}
		case css.BeginRulesetGrammar:
			selectors = append(selectors, strings.TrimSpace(string(value)+cssTokensString(parser.Values())))
		case css.EndRulesetGrammar:
			if len(selectors) > 0 {
				selectors = selectors[:len(selectors)-1]
			}
		case css.DeclarationGrammar, css.CustomPropertyGrammar:
			if layer != wantedLayer || len(selectors) == 0 || !cssSelectorListContains(selectors[len(selectors)-1], wantedSelector) {
				continue
			}
			property := strings.ToLower(strings.TrimSpace(string(value)))
			if required[property] == strings.ToLower(strings.TrimSpace(cssTokensString(parser.Values()))) {
				found[property] = true
			}
		}
	}

	violations := make([]cssMediaViolation, 0, len(required))
	for property, value := range required {
		if !found[property] {
			violations = append(violations, cssMediaViolation{
				line:    layerLine,
				message: fmt.Sprintf("%s layer must set %s: %s on selector %s", wantedLayer, property, value, wantedSelector),
			})
		}
	}
	return violations
}

func containsCSSIDSelector(selector string) bool {
	bracketDepth := 0
	var quote rune
	escaped := false
	for _, char := range selector {
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			continue
		}
		switch char {
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case '#':
			if bracketDepth == 0 {
				return true
			}
		}
	}
	return false
}

func TestCSSRulesetGateChecksEmptyRules(t *testing.T) {
	for _, test := range []struct {
		name     string
		layer    string
		selector string
		want     int
	}{
		{name: "empty unlayered rule", selector: ".empty", want: 1},
		{name: "empty undocumented layer", layer: "overrides", selector: ".empty", want: 1},
		{name: "empty ID rule", layer: "base", selector: "#empty", want: 1},
		{name: "functional ID rule", layer: "base", selector: ".item:not(#empty)", want: 1},
		{name: "hash in attribute string", layer: "base", selector: `[href="#section"]`},
		{name: "empty over-specific component", layer: "components", selector: ".a.b.c.d.e", want: 1},
		{name: "layered valid empty rule", layer: "components", selector: ".empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := len(cssRulesetViolations(test.layer, test.selector)); got != test.want {
				t.Fatalf("cssRulesetViolations(%q, %q) returned %d violations, want %d", test.layer, test.selector, got, test.want)
			}
		})
	}
}

func TestCSSResetLayerResetsBoxSizingMarginAndPadding(t *testing.T) {
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]string{
		"box-sizing": "border-box",
		"margin":     "0",
		"padding":    "0",
	}
	if violations := cssLayerDeclarationViolations(common, "reset", "*", required); len(violations) != 0 {
		t.Fatalf("embedded reset layer violates the CSS contract: %+v", violations)
	}
	valid := []byte("@layer reset { *, *::before, *::after { box-sizing: border-box; margin: 0; padding: 0; } }")
	for _, test := range []struct {
		name string
		css  []byte
		want string
	}{
		{name: "missing box sizing", css: []byte("@layer reset { *, *::before, *::after { margin: 0; padding: 0; } }"), want: "reset layer must set box-sizing: border-box"},
		{name: "missing margin reset", css: []byte("@layer reset { *, *::before, *::after { box-sizing: border-box; padding: 0; } }"), want: "reset layer must set margin: 0"},
		{name: "missing padding reset", css: []byte("@layer reset { *, *::before, *::after { box-sizing: border-box; margin: 0; } }"), want: "reset layer must set padding: 0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			violations := cssLayerDeclarationViolations(test.css, "reset", "*", required)
			for _, violation := range violations {
				if strings.Contains(violation.message, test.want) {
					return
				}
			}
			t.Fatalf("reset gate did not report %q: %+v", test.want, violations)
		})
	}
	if violations := cssLayerDeclarationViolations(valid, "reset", "*", required); len(violations) != 0 {
		t.Fatalf("valid reset layer was rejected: %+v", violations)
	}
}

func TestCSSIDSelectorDetectionSkipsAttributeStrings(t *testing.T) {
	for _, test := range []struct {
		selector string
		want     bool
	}{
		{selector: `a[href="#section"]`},
		{selector: `a[href^="#"]`},
		{selector: `#section`, want: true},
		{selector: `:not(#section)`, want: true},
		{selector: `[data-value="#"][aria-hidden="true"]`},
	} {
		if got := containsCSSIDSelector(test.selector); got != test.want {
			t.Errorf("containsCSSIDSelector(%q) = %t, want %t", test.selector, got, test.want)
		}
	}
}

var cssFlatControlSubject = regexp.MustCompile(`(?:^|[.#])(?:btn(?:-[a-z0-9_-]+)?|input(?:-[a-z0-9_-]+)?|section-card|badge)(?:$|[.#:\[])|^(?:button|input|select|textarea)(?:$|[.#:\[])`)
var cssPaletteShadowColor = regexp.MustCompile(`(?i)var\(\s*--color-(?:primary|error|success|warning|info)(?:-[a-z0-9_-]+)?\s*[,)]`)
var cssShadowNumber = regexp.MustCompile(`^-?(?:\d+(?:\.\d*)?|\.\d+)`)

func cssFlatControlGlowShadow(selector, value string) bool {
	if !cssPaletteShadowColor.MatchString(value) {
		return false
	}
	for _, branch := range splitCSSSelectorList(selector) {
		branch = strings.TrimSpace(branch)
		if strings.Contains(strings.ToLower(branch), ":focus-visible") {
			continue
		}
		subject := cssSelectorSubject(branch)
		if !cssFlatControlSubject.MatchString(subject) {
			continue
		}
		for _, shadow := range strings.Split(value, ",") {
			color := cssPaletteShadowColor.FindStringIndex(shadow)
			if color == nil {
				continue
			}
			var lengths []string
			for _, token := range strings.Fields(shadow[:color[0]]) {
				if number := cssShadowNumber.FindString(token); number != "" {
					lengths = append(lengths, number)
				}
			}
			if len(lengths) >= 3 {
				blur, err := strconv.ParseFloat(lengths[2], 64)
				if err == nil && blur != 0 {
					return true
				}
			}
		}
	}
	return false
}

func cssSelectorSubject(selector string) string {
	depth := 0
	start := 0
	for index, char := range selector {
		switch char {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case ' ', '\t', '\n', '>', '+', '~':
			if depth == 0 {
				start = index + 1
			}
		}
	}
	return strings.TrimSpace(selector[start:])
}

func TestCSSSpecificityIncludesFunctionalPseudoSelectors(t *testing.T) {
	for _, test := range []struct {
		selector string
		ids      int
		classes  int
		elements int
		exceeds  bool
	}{
		{selector: ".modal:has(.cookie-preferences-cancel)[open]:not([data-js-modal])", classes: 4},
		{selector: ".item:has(.a.b.c.d)", classes: 5, exceeds: true},
		{selector: ".item:not(.a, #excluded)", ids: 1, classes: 1, exceeds: true},
		{selector: ".item:where(#ignored.deep)", classes: 1},
		{selector: "li:nth-child(2n of .item#selected)", ids: 1, classes: 2, elements: 1, exceeds: true},
		{selector: "main#app .item::before", ids: 1, classes: 1, elements: 2, exceeds: true},
	} {
		ids, classes, elements := cssSpecificity(test.selector)
		if ids != test.ids || classes != test.classes || elements != test.elements {
			t.Errorf("cssSpecificity(%q) = (%d,%d,%d), want (%d,%d,%d)", test.selector, ids, classes, elements, test.ids, test.classes, test.elements)
		}
		if got := cssSpecificityExceeds(test.selector, 0, 4, 1); got != test.exceeds {
			t.Errorf("cssSpecificityExceeds(%q) = %t, want %t", test.selector, got, test.exceeds)
		}
	}
	if parts := splitCSSSelectorList(":is(.one, .two#selected), .fallback"); len(parts) != 2 {
		t.Fatalf("splitCSSSelectorList() returned %d selectors, want 2", len(parts))
	}
}

func componentSelectorUsesForeignClass(selector string) bool {
	owners := componentClassOwners()
	segments := regexp.MustCompile(`\s+|[>+~]`).Split(strings.TrimSpace(selector), -1)
	if len(segments) < 2 {
		return false
	}
	className := regexp.MustCompile(`\.([a-z][a-z0-9_-]*)`)
	subjectOwners := make(map[string]bool)
	for _, match := range className.FindAllStringSubmatch(segments[len(segments)-1], -1) {
		if owner := owners[match[1]]; owner != "" {
			subjectOwners[owner] = true
		}
	}
	if len(subjectOwners) == 0 {
		return false
	}
	for _, segment := range segments[:len(segments)-1] {
		for _, match := range className.FindAllStringSubmatch(segment, -1) {
			if owner := owners[match[1]]; owner != "" && !subjectOwners[owner] {
				return true
			}
		}
	}
	return false
}

func componentClassOwners() map[string]string {
	owners := make(map[string]string)
	groups := map[string]string{
		"button":              "btn btn-primary btn-secondary btn-danger btn-ghost btn-icon btn--block btn-sm btn-lg btn-xl submit-loading-text is-loading",
		"input":               "input input-sm input-lg",
		"section-card":        "section-card section-card--flush",
		"form-group":          "form-group form-group-label form-group-help form-group-error form-group--error form-group--success form-group--wide form-group--short",
		"toggle":              "toggle toggle-track toggle-thumb toggle-label toggle-help toggle-sm toggle-lg",
		"check":               "check check-box check-label",
		"tile":                "tile tile-icon tile-label tile-sm tile-lg tile-xl",
		"badge":               "badge badge-ok badge-warning badge-error badge-info badge-neutral badge-production badge-development badge-debug badge-sm badge-lg",
		"alert":               "alert alert-title alert-info alert-success alert-warning alert-error",
		"toast":               "toast-container toast toast-icon toast-message toast-progress toast-close toast-success toast-info toast-warning toast-error toast-removing toast-visible toast-flash flash-message flash-success flash-info flash-warning flash-error",
		"modal":               "modal modal-header modal-body modal-actions is-closing cookie-preferences-cancel",
		"table":               "table-wrapper data-table",
		"navigation":          "nav-links nav-link nav-panel nav-toggle nav-overlay nav-checkbox nav-close nav-collapsed",
		"header-footer":       "site-header site-brand site-header-actions site-header-link site-footer site-footer-link footer-onion footer-i2p",
		"hub-list":            "hub-list hub-item hub-link hub-icon hub-title hub-desc",
		"search-form":         "search-form search-form-row search-form-input search-form--lead",
		"filter-bar":          "filter-bar filter-bar-field filter-bar-toggle",
		"result-list":         "result-list result-item result-title result-meta result-desc result-actions result-list--grid",
		"pagination":          "pagination pagination-link pagination-info",
		"stats":               "stats-grid stat stat-label stat-value",
		"tag":                 "tag-list tag tag-link tag-form tag-meta tag-remove tag--removable",
		"progress":            "progress",
		"info-list":           "info-list info-label info-value",
		"panel":               "panel panel-header panel-title panel-actions panel-toolbar panel-body panel-chevron panel--wide",
		"empty-state":         "empty-state empty-state-icon empty-state-title empty-state-message empty-state-lg empty-state-xl",
		"site-banner":         "site-banner site-banner-icon site-banner-text site-banner-dismiss site-banner-close site-banner-info site-banner-warning site-banner-error site-banner-success",
		"icon":                "icon icon-sm icon-lg icon-xl icon-hero icon--mirror",
		"code-copy":           "code-block code-content code-content--wrap code-block-multi code-header code-lang copy-btn copy-icon copy-text copy-value long-string onion-address i2p-address monospace-data ip-address uuid api-token hash is-copied",
		"stats-lists":         "feature-list feature-enabled feature-disabled node-list node-item",
		"preferences-actions": "preferences-actions preferences-reset",
		"gallery-preview":     "gallery-preview gallery-links gallery-hover gallery-active gallery-focus gallery-disabled gallery-loading",
		"banner-dock":         "banner-dock cookie-banner cookie-banner-content cookie-message cookie-buttons policy-link update-banner",
		"status":              "status status-ok status-info status-warning status-error status-neutral status-banner status-text status-icon spinner auto-refresh",
		"menu":                "menu dropdown dropdown-content dropdown-item",
		"admin-shell":         "topbar sidebar admin-footer notification-bell profile-menu avatar",
		"theme-toggle":        "theme-toggle-form theme-button",
		"skip-link":           "skip-link",
		"page-heading":        "page-header page-title page-lead",
		"breadcrumb":          "breadcrumb",
		"form-help":           "form-help",
		"contact-review":      "contact-review",
		"honeypot":            "honeypot honeypot-field",
		"token-management":    "token-management-layout token-list token-actions token-primary token-browser token-linked token-create token-revoke",
	}
	for owner, classList := range groups {
		for _, className := range strings.Fields(classList) {
			owners[className] = owner
		}
	}
	return owners
}

func TestComponentSelectorOwnership(t *testing.T) {
	for _, test := range []struct {
		selector string
		want     bool
	}{
		{selector: ".search-form-row > .input", want: true},
		{selector: ".gallery-preview .toast", want: true},
		{selector: ".status-banner .spinner", want: false},
		{selector: ".preferences-actions .preferences-reset", want: false},
		{selector: ".form-group .input", want: true},
		{selector: ".toggle input:checked + .toggle-track", want: false},
		{selector: ".section-card > :first-child", want: false},
		{selector: ".btn.is-loading .submit-loading-text", want: false},
		{selector: ".site-footer a", want: false},
	} {
		if got := componentSelectorUsesForeignClass(test.selector); got != test.want {
			t.Errorf("componentSelectorUsesForeignClass(%q) = %t, want %t", test.selector, got, test.want)
		}
	}
}

func TestBareElementDescendantOwnership(t *testing.T) {
	for _, test := range []struct {
		selector string
		want     bool
	}{
		{selector: ".info-list dt", want: false},
		{selector: ".data-table > td", want: false},
		{selector: ".code-block code", want: false},
		{selector: ".toggle > label", want: false},
		{selector: ".site-footer a", want: false},
		{selector: ".site-footer a[href]", want: false},
		{selector: ".site-footer p a", want: false},
		{selector: ".site-footer > p > a[href]", want: false},
		{selector: ".site-footer div p a", want: true},
		{selector: ".section-card h2", want: true},
		{selector: ".form-group label", want: true},
		{selector: ".form-group label:first-child", want: true},
	} {
		if got := bareElementDescendant(test.selector); got != test.want {
			t.Errorf("bareElementDescendant(%q) = %t, want %t", test.selector, got, test.want)
		}
	}
}

func TestComponentOwnershipInventoryIncludesProjectClasses(t *testing.T) {
	owners := componentClassOwners()
	for _, className := range []string{
		"status-banner", "spinner", "auto-refresh", "code-content--wrap", "onion-address", "uuid",
		"banner-dock", "cookie-banner-content", "policy-link", "update-banner", "menu", "dropdown-content",
		"token-management-layout", "token-revoke", "preferences-reset", "honeypot-field", "contact-review",
		"form-help", "page-header", "page-title", "gallery-preview", "gallery-loading", "site-footer-link",
	} {
		if owners[className] == "" {
			t.Errorf("component ownership inventory does not assign .%s", className)
		}
	}
}

func isAllowedPrintColor(printOverride bool, value string) bool {
	return printOverride && (value == "white" || value == "black")
}

func validCSSPropertyDirection(property, value string) bool {
	if strings.Contains(property, "inline-size") || strings.Contains(property, "block-size") || property == "left" || property == "right" || property == "top" || property == "bottom" ||
		property == "inset" ||
		strings.HasPrefix(property, "margin-left") || strings.HasPrefix(property, "margin-right") ||
		strings.HasPrefix(property, "margin-top") || strings.HasPrefix(property, "margin-bottom") ||
		strings.HasPrefix(property, "padding-left") || strings.HasPrefix(property, "padding-right") ||
		strings.HasPrefix(property, "padding-top") || strings.HasPrefix(property, "padding-bottom") ||
		strings.HasPrefix(property, "inset-left") || strings.HasPrefix(property, "inset-right") ||
		strings.HasPrefix(property, "inset-top") || strings.HasPrefix(property, "inset-bottom") ||
		strings.HasPrefix(property, "border-left") || strings.HasPrefix(property, "border-right") ||
		strings.HasPrefix(property, "border-top") || strings.HasPrefix(property, "border-bottom") ||
		strings.Contains(property, "top-left-radius") || strings.Contains(property, "top-right-radius") ||
		strings.Contains(property, "bottom-left-radius") || strings.Contains(property, "bottom-right-radius") {
		return false
	}
	if property == "margin" || property == "padding" || property == "border-width" || property == "border-style" || property == "border-color" {
		values := splitCSSShorthandValues(value)
		return len(values) <= 3 || len(values) != 4 || strings.EqualFold(values[1], values[3])
	}
	if property == "border-radius" && !symmetricCSSRadius(value) {
		return false
	}
	if (property == "text-align" || property == "float" || property == "clear") && (strings.TrimSpace(strings.ToLower(value)) == "left" || strings.TrimSpace(strings.ToLower(value)) == "right") {
		return false
	}
	return true
}

func splitCSSShorthandValues(value string) []string {
	values := make([]string, 0, 4)
	start, depth := -1, 0
	var quote byte
	escaped := false
	for index := 0; index <= len(value); index++ {
		var current byte
		if index < len(value) {
			current = value[index]
		}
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
			if start < 0 {
				start = index
			}
			continue
		}
		switch current {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
		if (index == len(value) || current == ' ' || current == '\t' || current == '\n' || current == '\r') && depth == 0 {
			if start >= 0 {
				values = append(values, strings.TrimSpace(value[start:index]))
				start = -1
			}
			continue
		}
		if start < 0 {
			start = index
		}
	}
	return values
}

func symmetricCSSRadius(value string) bool {
	groups := make([]string, 0, 2)
	start, depth := 0, 0
	var quote byte
	escaped := false
	for index := 0; index <= len(value); index++ {
		var current byte
		if index < len(value) {
			current = value[index]
		}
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
		if current == '(' {
			depth++
		} else if current == ')' && depth > 0 {
			depth--
		}
		if (current == '/' || index == len(value)) && depth == 0 {
			groups = append(groups, strings.TrimSpace(value[start:index]))
			start = index + 1
		}
	}
	if len(groups) == 0 || len(groups) > 2 {
		return false
	}
	for _, group := range groups {
		values := splitCSSShorthandValues(group)
		if len(values) == 0 || len(values) > 4 {
			return false
		}
		for _, value := range values[1:] {
			if !strings.EqualFold(values[0], value) {
				return false
			}
		}
	}
	return true
}

func TestCSSSizingUsesPhysicalProperties(t *testing.T) {
	for _, property := range []string{"inline-size", "block-size", "min-inline-size", "max-block-size"} {
		if validCSSPropertyDirection(property, "100%") {
			t.Errorf("logical sizing property %q was accepted", property)
		}
	}
	for _, property := range []string{"width", "height", "min-width", "max-height", "overflow-x", "overflow-y"} {
		if !validCSSPropertyDirection(property, "100%") {
			t.Errorf("physical sizing/overflow property %q was rejected", property)
		}
	}
}

var literalColor = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|rgba?\s*\(|hsla?\s*\()`)

func hasLiteralColor(value string) bool {
	return literalColor.MatchString(value)
}

func cssTokensString(tokens []css.Token) string {
	var value strings.Builder
	for _, token := range tokens {
		value.Write(token.Data)
	}
	return value.String()
}

func tokenBoundProperty(property string) bool {
	return property == "color" || strings.Contains(property, "color") || property == "fill" || property == "stroke" ||
		property == "font-size" || strings.HasPrefix(property, "margin") || strings.HasPrefix(property, "padding") ||
		property == "gap" || property == "row-gap" || property == "column-gap" || property == "border-radius" ||
		strings.Contains(property, "width") || strings.Contains(property, "height") || property == "flex-basis" ||
		property == "outline-offset" || property == "column-width"
}

var cssDimension = regexp.MustCompile(`(?i)(?:^|[\s,(=+*/-])[-+]?(?:[1-9]\d*(?:\.\d+)?|0?\.\d*[1-9]\d*)(?:px|rem|em|dvw|dvh|dvmin|dvmax|svw|svh|svmin|svmax|lvw|lvh|lvmin|lvmax|vw|vh|vmin|vmax|cqw|cqh|cqmin|cqmax|ch|ex|cap|ic|lh|rlh|pt|pc|in|cm|mm|q)(?:\b|$)`)
var cssDuration = regexp.MustCompile(`(?i)(?:^|[\s,(=+*/-])[-+]?(?:[1-9]\d*(?:\.\d+)?|0?\.\d*[1-9]\d*)(?:ms|s)(?:\b|$)`)
var cssVarOrEnv = regexp.MustCompile(`(?i)(?:var|env)\([^)]*\)`)

func hasUnboundTokenValue(value string) bool {
	withoutFunctions := cssVarOrEnv.ReplaceAllString(strings.TrimSpace(value), "")
	return cssDimension.MatchString(withoutFunctions)
}

func TestCSSAsymmetricPhysicalShorthandsAreRejected(t *testing.T) {
	for _, test := range []struct {
		name     string
		property string
		value    string
		want     bool
	}{
		{name: "margin asymmetric left and right", property: "margin", value: "1rem 2rem 3rem 4rem"},
		{name: "padding asymmetric left and right", property: "padding", value: "1rem 2rem 3rem 4rem"},
		{name: "border width asymmetric left and right", property: "border-width", value: "1px 2px 3px 4px"},
		{name: "border color asymmetric left and right", property: "border-color", value: "red blue red green"},
		{name: "border radius asymmetric corners", property: "border-radius", value: "var(--radius-sm) var(--radius-lg)"},
		{name: "margin symmetric shorthand", property: "margin", value: "1rem 2rem 3rem 2rem", want: true},
		{name: "padding symmetric two-value shorthand", property: "padding", value: "var(--space-2) var(--space-4)", want: true},
		{name: "border radius uniform ellipse", property: "border-radius", value: "4px / 8px", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := validCSSPropertyDirection(test.property, test.value); got != test.want {
				t.Errorf("validCSSPropertyDirection(%q, %q) = %t, want %t", test.property, test.value, got, test.want)
			}
		})
	}
}

func hasUnboundCSSDimension(value string) bool {
	return cssDimension.MatchString(cssVarOrEnv.ReplaceAllString(value, ""))
}

func hasUnboundCSSDuration(value string) bool {
	return cssDuration.MatchString(cssVarOrEnv.ReplaceAllString(value, ""))
}

func isAllowedCSSDimension(property, selector, value string) bool {
	selector = strings.TrimSpace(selector)
	value = strings.TrimSpace(value)
	return property == "min-height" && selector == "body" && value == "100dvh" ||
		property == "height" && strings.Contains(selector, ".nav-panel") && value == "100dvh" ||
		property == "width" && strings.Contains(selector, ".nav-panel") && strings.Contains(value, "85vw")
}

func TestCSSLiteralDimensionsAndDurationsRequireTokens(t *testing.T) {
	for _, value := range []string{"17.5rem", "1em", "2px", "100dvh", "-100vw", "0.8s", "300ms", "calc(100vw - 2rem)"} {
		if !hasUnboundCSSDimension(value) && !hasUnboundCSSDuration(value) {
			t.Errorf("literal CSS dimension or duration %q was not detected", value)
		}
	}
	for _, value := range []string{"var(--drawer-width)", "100%", "0", "0px", "0s", "auto", "none"} {
		if hasUnboundCSSDimension(value) || hasUnboundCSSDuration(value) {
			t.Errorf("token, percentage, zero, or keyword %q was detected as a literal dimension or duration", value)
		}
	}
	if hasUnboundTokenValue("100%") || hasUnboundTokenValue("var(--drawer-width)") {
		t.Fatal("token-bound values reject a documented percentage or custom property")
	}
	if !hasUnboundTokenValue("2rem") {
		t.Fatal("token-bound values accept an un-tokenized dimension")
	}
	if !isAllowedCSSDimension("min-height", "body", "100dvh") {
		t.Fatal("the documented page-shell viewport height exception was rejected")
	}
	if !isAllowedCSSDimension("width", ".nav-panel", "min(var(--drawer-width), 85vw)") {
		t.Fatal("the documented navigation drawer width was rejected")
	}
}

func TestNamedColorsAreRejectedInShorthandProperties(t *testing.T) {
	for _, test := range []struct {
		property string
		value    string
	}{
		{property: "border", value: "1px solid white"},
		{property: "box-shadow", value: "0 0 4px black"},
		{property: "background", value: "var(--color-bg), red"},
		{property: "border-inline-start-color", value: "blue"},
	} {
		if !hasNamedColor(test.property, test.value) {
			t.Errorf("hasNamedColor(%q, %q) = false, want true", test.property, test.value)
		}
	}
	if hasNamedColor("background", "var(--color-bg)") {
		t.Fatal("a tokenized background color was classified as a named color")
	}
}

var cssNamedColor = regexp.MustCompile(
	`(?i)(?:^|[^a-z-])(?:` + strings.Join(strings.Fields(`
		aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan
		darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet
		deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon
		lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred
		midnightblue mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue
		saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen
	`), "|") + `)(?:$|[^a-z-])`,
)

func hasNamedColor(property, value string) bool {
	property = strings.ToLower(property)
	if property != "background" && property != "color" && property != "fill" && property != "stroke" &&
		property != "border" && !strings.HasPrefix(property, "border-") && property != "outline" &&
		property != "box-shadow" && property != "text-shadow" && !strings.Contains(property, "-color") {
		return false
	}
	return cssNamedColor.MatchString(cssVarOrEnv.ReplaceAllString(value, ""))
}

func cssSpecificity(selector string) (ids, classes, elements int) {
	for _, part := range splitCSSSelectorList(selector) {
		partIDs, partClasses, partElements := cssSingleSelectorSpecificity(part)
		if partIDs > ids || partIDs == ids && (partClasses > classes || partClasses == classes && partElements > elements) {
			ids, classes, elements = partIDs, partClasses, partElements
		}
	}
	return ids, classes, elements
}

func cssSpecificityExceeds(selector string, maxIDs, maxClasses, maxElements int) bool {
	ids, classes, elements := cssSpecificity(selector)
	return ids > maxIDs || ids == maxIDs && (classes > maxClasses || classes == maxClasses && elements > maxElements)
}

func splitCSSSelectorList(selector string) []string {
	parts := make([]string, 0, 1)
	start, brackets, parentheses := 0, 0, 0
	for index := 0; index < len(selector); index++ {
		switch selector[index] {
		case '[':
			brackets++
		case ']':
			if brackets > 0 {
				brackets--
			}
		case '(':
			if brackets == 0 {
				parentheses++
			}
		case ')':
			if brackets == 0 && parentheses > 0 {
				parentheses--
			}
		case ',':
			if brackets == 0 && parentheses == 0 {
				parts = append(parts, selector[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, selector[start:])
}

func cssSingleSelectorSpecificity(selector string) (ids, classes, elements int) {
	expectType := true
	for index := 0; index < len(selector); {
		current := selector[index]
		switch {
		case current == '[':
			end := cssSelectorClosingIndex(selector, index, '[', ']')
			if end < 0 {
				return
			}
			classes++
			index = end + 1
			expectType = false
		case current == '#':
			ids++
			index = cssSelectorIdentEnd(selector, index+1)
			expectType = false
		case current == '.':
			classes++
			index = cssSelectorIdentEnd(selector, index+1)
			expectType = false
		case current == ':':
			pseudoElement := index+1 < len(selector) && selector[index+1] == ':'
			nameStart := index + 1
			if pseudoElement {
				nameStart++
			}
			nameEnd := cssSelectorIdentEnd(selector, nameStart)
			name := strings.ToLower(selector[nameStart:nameEnd])
			if nameEnd < len(selector) && selector[nameEnd] == '(' {
				end := cssSelectorClosingIndex(selector, nameEnd, '(', ')')
				if end < 0 {
					return
				}
				argument := selector[nameEnd+1 : end]
				switch {
				case !pseudoElement && name == "where":
				case !pseudoElement && (name == "is" || name == "not" || name == "has"):
					argIDs, argClasses, argElements := cssSpecificity(argument)
					ids += argIDs
					classes += argClasses
					elements += argElements
				case !pseudoElement && (name == "nth-child" || name == "nth-last-child"):
					classes++
					if ofIndex := cssNthChildOfIndex(argument); ofIndex >= 0 {
						argIDs, argClasses, argElements := cssSpecificity(argument[ofIndex+2:])
						ids += argIDs
						classes += argClasses
						elements += argElements
					}
				default:
					if pseudoElement {
						elements++
					} else {
						classes++
					}
				}
				index = end + 1
			} else {
				if pseudoElement {
					elements++
				} else if name != "where" {
					classes++
				}
				index = nameEnd
			}
			expectType = false
		case current == '*' && expectType:
			index++
			expectType = false
		case cssSelectorIdentStart(current):
			end := cssSelectorIdentEnd(selector, index)
			if expectType {
				elements++
			}
			index = end
			expectType = false
		case current == ' ' || current == '\t' || current == '\n' || current == '\r' || current == '>' || current == '+' || current == '~' || current == ',':
			index++
			expectType = true
		default:
			index++
		}
	}
	return
}

func cssSelectorIdentStart(value byte) bool {
	return value == '_' || value == '-' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= 0x80
}

func cssSelectorIdentEnd(selector string, start int) int {
	index := start
	for index < len(selector) && (cssSelectorIdentStart(selector[index]) || selector[index] >= '0' && selector[index] <= '9') {
		index++
	}
	return index
}

func cssSelectorClosingIndex(selector string, start int, opening, closing byte) int {
	depth := 0
	for index := start; index < len(selector); index++ {
		switch selector[index] {
		case opening:
			depth++
		case closing:
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return -1
}

func cssNthChildOfIndex(argument string) int {
	depth := 0
	for index := 0; index+1 < len(argument); index++ {
		switch argument[index] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case 'o', 'O':
			if depth == 0 && strings.EqualFold(argument[index:index+2], "of") && (index == 0 || argument[index-1] == ' ' || argument[index-1] == '\t') && (index+2 == len(argument) || argument[index+2] == ' ' || argument[index+2] == '\t') {
				return index
			}
		}
	}
	return -1
}

func bareElementDescendant(selector string) bool {
	parts := regexp.MustCompile(`[\s>+~]+`).Split(strings.TrimSpace(selector), -1)
	if len(parts) < 2 {
		return false
	}
	subject := regexp.MustCompile(`^([a-z][a-z0-9-]*)(?:\[[^]]*\]|:{1,2}[a-z][a-z0-9-]*(?:\([^)]*\))?)*$`).FindStringSubmatch(parts[len(parts)-1])
	if len(subject) != 2 {
		return false
	}
	if componentOwnsBareElement(parts[:len(parts)-1], subject[1]) {
		return false
	}
	return true
}

func componentOwnsBareElement(ancestors []string, element string) bool {
	ownedElements := map[string]map[string]bool{
		"info-list":  {"dt": true, "dd": true},
		"data-table": {"th": true, "td": true},
		"code-block": {"pre": true, "code": true},
		"copy-value": {"code": true, "a": true},
		"token-list": {"li": true},
		"toggle":     {"input": true, "label": true},
	}
	classes := regexp.MustCompile(`\.([a-z][a-z0-9_-]*)`)
	for index, ancestor := range ancestors {
		for _, match := range classes.FindAllStringSubmatch(ancestor, -1) {
			if ownedElements[match[1]][element] {
				return true
			}
			if match[1] == "site-footer" && element == "p" && index == len(ancestors)-1 {
				return true
			}
			if match[1] == "site-footer" && element == "a" {
				return index == len(ancestors)-1 || (index == len(ancestors)-2 && regexp.MustCompile(`^p(?:\[[^]]*\]|:{1,2}[a-z][a-z0-9-]*(?:\([^)]*\))?)*$`).MatchString(ancestors[len(ancestors)-1]))
			}
		}
	}
	return false
}
