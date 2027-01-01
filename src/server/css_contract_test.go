package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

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
			t.Errorf("%s", cssRuleDiagnostic(stylesheet, data, offset, "no-template-actions", "contains a template action in a plain CSS file"))
			return nil
		}
		if path.Base(stylesheet) == "common.css" {
			for _, violation := range cssMediaBehaviorViolations(data) {
				t.Errorf("%s:%d [%s] %s", stylesheet, violation.line, violation.rule, violation.message)
			}
		}
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		layer := ""
		layerParents := make([]string, 0, 4)
		printOverride := false
		printParents := make([]bool, 0, 4)
		importantOverride := false
		importantParents := make([]bool, 0, 4)
		forcedColorsOverride := false
		forcedColorsParents := make([]bool, 0, 4)
		selectors := make([]string, 0, 2)
		for {
			grammar, _, value := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := cssParserErrorDiagnostic(stylesheet, data, parser); err != nil {
					return err
				}
				break
			}
			switch grammar {
			case css.BeginAtRuleGrammar:
				layerParents = append(layerParents, layer)
				atRule := strings.ToLower(strings.TrimSpace(string(value)) + cssTokensString(parser.Values()))
				printParents = append(printParents, printOverride)
				importantParents = append(importantParents, importantOverride)
				forcedColorsParents = append(forcedColorsParents, forcedColorsOverride)
				printMedia, reducedMotionMedia := cssImportantOverrideMedia(atRule)
				if printMedia {
					printOverride = true
				}
				if printMedia || reducedMotionMedia {
					importantOverride = true
				}
				if cssForcedColorsMedia(atRule) {
					forcedColorsOverride = true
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
				if len(forcedColorsParents) > 0 {
					forcedColorsOverride = forcedColorsParents[len(forcedColorsParents)-1]
					forcedColorsParents = forcedColorsParents[:len(forcedColorsParents)-1]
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
				checkCSSDeclaration(t, stylesheet, data, parser, layer, printOverride, importantOverride, forcedColorsOverride, selectors, value)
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
	for _, diagnostic := range cssFocusVisibleDiagnostics(focusVisibleRules, focusVisibleRingFound) {
		t.Error(diagnostic)
	}
}

func TestCSSFocusVisibleDiagnosticsIncludeSourceLocation(t *testing.T) {
	tests := []struct {
		name       string
		locations  []string
		ringFound  bool
		wantSubstr string
	}{
		{name: "missing rule", wantSubstr: "static/css/common.css:1"},
		{name: "missing ring", locations: []string{"static/css/common.css:8"}, wantSubstr: "static/css/common.css:8"},
		{name: "valid", locations: []string{"static/css/common.css:8"}, ringFound: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := cssFocusVisibleDiagnostics(test.locations, test.ringFound)
			if test.wantSubstr == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("cssFocusVisibleDiagnostics() = %v, want no diagnostics", diagnostics)
				}
				return
			}
			if len(diagnostics) == 0 || !strings.Contains(diagnostics[0], test.wantSubstr) || !strings.Contains(diagnostics[0], "focus-visible") {
				t.Fatalf("cssFocusVisibleDiagnostics() = %v, want location %q and rule", diagnostics, test.wantSubstr)
			}
		})
	}
}

func TestCSSRequiredBlockDiagnosticsIncludeSourceLocation(t *testing.T) {
	if got := cssRequiredBlockDiagnostic("reduced-motion", nil, 0); got != "static/css/common.css:1 [required-reduced-motion] found 0 blocks, want exactly one" {
		t.Fatalf("missing block diagnostic = %q", got)
	}
	if got := cssRequiredBlockDiagnostic("print", []string{"static/css/common.css:4", "static/css/common.css:12"}, 2); got != "static/css/common.css:4, static/css/common.css:12 [required-print] found 2 blocks, want exactly one" {
		t.Fatalf("duplicate block diagnostic = %q", got)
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
	rule    string
	message string
}

func cssFocusVisibleDiagnostics(locations []string, ringFound bool) []string {
	var diagnostics []string
	if len(locations) != 1 {
		location := strings.Join(locations, ", ")
		if location == "" {
			location = "static/css/common.css:1"
		}
		diagnostics = append(diagnostics, fmt.Sprintf("%s [focus-visible] found %d base rules, want exactly one", location, len(locations)))
	}
	if !ringFound {
		location := "static/css/common.css:1"
		if len(locations) > 0 {
			location = locations[0]
		}
		diagnostics = append(diagnostics, fmt.Sprintf("%s [focus-visible] base rule must draw the shared --focus-ring token", location))
	}
	return diagnostics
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
		violations = append(violations, cssMediaViolation{line: reducedLine, rule: "reduced-motion", message: "reduced-motion utilities must remove animation and transition for every element"})
	}
	if !hasCSSMediaDeclaration(rules, reducedQuery, "utilities", "*", "scroll-behavior", "auto") {
		violations = append(violations, cssMediaViolation{line: reducedLine, rule: "reduced-motion", message: "reduced-motion utilities must set scroll-behavior to auto"})
	}
	if !hasCSSMediaDeclaration(rules, printQuery, "utilities", "body", "background", "white") ||
		!hasCSSMediaDeclaration(rules, printQuery, "utilities", "body", "color", "black") {
		violations = append(violations, cssMediaViolation{line: printLine, rule: "print", message: "print utilities must use a white background and black text"})
	}
	for _, selector := range []string{".site-header", ".nav-panel", ".nav-overlay", ".toast-container", ".banner-dock", ".cookie-banner", ".site-banner", ".update-banner"} {
		if !hasCSSMediaDeclaration(rules, printQuery, "utilities", selector, "display", "none") {
			violations = append(violations, cssMediaViolation{line: printLine, rule: "print", message: "print utilities must hide " + selector})
		}
	}
	if !hasCSSMediaDeclarationContaining(rules, printQuery, "utilities", "a[href]::after", "content", "attr(href)") {
		violations = append(violations, cssMediaViolation{line: printLine, rule: "print", message: "print utilities must show link URLs"})
	}
	forcedColorsQuery := "@media (forced-colors: active)"
	forcedColorsLine := mediaLines[forcedColorsQuery]
	if forcedColorsLine == 0 {
		forcedColorsLine = 1
	}
	for _, selector := range []string{".input", ".btn", ".tile", ".toggle-track"} {
		if !hasCSSMediaDeclaration(rules, forcedColorsQuery, "components", selector, "border-color", "canvastext") {
			violations = append(violations, cssMediaViolation{line: forcedColorsLine, rule: "forced-colors", message: "forced-colors components must preserve the " + selector + " border with CanvasText"})
		}
	}
	if !hasCSSMediaDeclarationContaining(rules, forcedColorsQuery, "components", ":focus-visible", "outline", "highlight") {
		violations = append(violations, cssMediaViolation{line: forcedColorsLine, rule: "forced-colors", message: "forced-colors components must preserve focus rings with Highlight"})
	}
	contrastQuery := "@media (prefers-contrast: more)"
	contrastLine := mediaLines[contrastQuery]
	if contrastLine == 0 {
		contrastLine = 1
	}
	for _, selector := range []string{".input", ".btn", ".tile", ".toggle-track"} {
		if !hasCSSMediaDeclaration(rules, contrastQuery, "components", selector, "border-color", "var(--color-text)") {
			violations = append(violations, cssMediaViolation{line: contrastLine, rule: "prefers-contrast", message: "high-contrast components must raise the " + selector + " border to --color-text"})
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
	if exemptCatalogStylesheet("static/css/vendor/library.css") {
		t.Fatal("third-party CSS under static/css/vendor bypasses catalog contract checks")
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

func cssForcedColorsMedia(atRule string) bool {
	normalized := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(atRule))), "")
	return normalized == "@media(forced-colors:active)"
}

func TestCSSSystemColorsRequireForcedColors(t *testing.T) {
	for _, test := range []struct {
		value              string
		forcedColorsActive bool
		wantViolation      bool
	}{
		{value: "Canvas", wantViolation: true},
		{value: "ButtonText", wantViolation: true},
		{value: "WindowText", wantViolation: true},
		{value: "CanvasText", wantViolation: true},
		{value: "Highlight", wantViolation: true},
		{value: "Canvas", forcedColorsActive: true},
		{value: "ButtonText", forcedColorsActive: true},
		{value: "CanvasText", forcedColorsActive: true},
		{value: "Highlight", forcedColorsActive: true},
		{value: "var(--color-text)"},
		{value: `content: "CanvasText"`},
	} {
		if got := hasUnscopedCSSSystemColor(test.value, test.forcedColorsActive); got != test.wantViolation {
			t.Errorf("hasUnscopedCSSSystemColor(%q, %t) = %t, want %t", test.value, test.forcedColorsActive, got, test.wantViolation)
		}
	}
}

var cssSystemColor = regexp.MustCompile(`(?i)(?:^|[^a-z-])(?:accentcolor(?:text)?|activeborder|activecaption|activetext|appworkspace|background|buttonborder|buttonface|buttonhighlight|buttonshadow|buttontext|canvas(?:text)?|captiontext|field(?:text)?|graytext|highlight(?:text)?|inactiveborder|inactivecaption(?:text)?|infobackground|infotext|linktext|mark(?:text)?|menu(?:text)?|scrollbar|selecteditem(?:text)?|threed(?:darkshadow|face|highlight|lightshadow|shadow)|visitedtext|window(?:frame|text)?)(?:$|[^a-z-])`)

func hasUnscopedCSSSystemColor(value string, forcedColorsOverride bool) bool {
	if forcedColorsOverride {
		return false
	}
	value = string(stripCSSComments([]byte(value)))
	value = cssMaskQuotedStrings(value)
	return cssSystemColor.MatchString(value)
}

func cssMaskQuotedStrings(value string) string {
	masked := []byte(value)
	var quote byte
	escaped := false
	for index := range masked {
		current := masked[index]
		if quote != 0 {
			masked[index] = ' '
			if escaped {
				escaped = false
				continue
			}
			switch current {
			case '\\':
				escaped = true
			case quote:
				quote = 0
			}
			continue
		}
		if current == '\'' || current == '"' {
			quote = current
			masked[index] = ' '
		}
	}
	return string(masked)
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

func TestCSSRejectsTransitionAllAcrossComments(t *testing.T) {
	for _, value := range []string{
		"all 200ms ease",
		"opacity 200ms, all 1s",
		"/* comment */ all 200ms",
	} {
		if !hasAllTransition(value) {
			t.Errorf("hasAllTransition(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		"opacity 200ms ease",
		"background-color var(--transition-fast)",
		"cubic-bezier(0, 0, 1, 1) 200ms",
	} {
		if hasAllTransition(value) {
			t.Errorf("hasAllTransition(%q) = true, want false", value)
		}
	}
}

func TestScopedJavaScriptFeatureMatrix(t *testing.T) {
	tests := []struct {
		name      string
		files     []string
		idea      string
		templates fstest.MapFS
		routes    []string
		wantRule  string
		wantSite  string
	}{
		{
			name:   "declared page feature is loaded by its registered page",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause or resume refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
		},
		{
			name:   "missing IDEA feature row",
			files:  []string{"static/js/pages/health.js"},
			idea:   "### JavaScript features\n| Feature | File | Page or component | User action and why HTML/CSS cannot do it |\n|---|---|---|---|\n",
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-feature-inventory",
			wantSite: "IDEA.md:1",
		},
		{
			name:  "missing registered page",
			files: []string{"static/js/pages/health.js"},
			idea:  scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-scope-target",
			wantSite: "IDEA.md:4",
		},
		{
			name:   "page hook must be in its page template",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-other" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-scope-target",
			wantSite: "template/page/health.tmpl:1",
		},
		{
			name:   "page template must request its file",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-template-loading",
			wantSite: "template/page/health.tmpl:1",
		},
		{
			name:   "comment mentioning the file does not request it",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", "<!-- data-scoped-script=\"static/js/pages/health.js\" -->\n<main class=\"page-health\"></main>",
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-template-loading",
			wantSite: "template/page/health.tmpl:2",
		},
		{
			name:   "inert text mentioning the file does not request it",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", "<main class=\"page-health\">static/js/pages/health.js</main>",
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-template-loading",
			wantSite: "template/page/health.tmpl:1",
		},
		{
			name:   "emission must follow app.js and appear once",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML and CSS cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", `<script src="{{asset .BaseURL "/static/js/pages/health.js" .BuildStamp}}" defer></script>
<script src="{{asset .BaseURL "/static/js/app.js" .BuildStamp}}" defer></script>`,
			),
			wantRule: "javascript-script-emission",
			wantSite: "template/partial/scripts.tmpl:1",
		},
		{
			name:   "missing scripts partial reports its template location",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
			),
			wantRule: "javascript-script-emission",
			wantSite: "template/partial/scripts.tmpl:1",
		},
		{
			name:  "declared component feature is loaded by an existing component",
			files: []string{"static/js/components/search.js"},
			idea:  scopedJavaScriptIdea("static/js/components/search.js", "search", "Visitors submit the form; JavaScript is required because HTML, CSS, and the server cannot update results in place."),
			templates: scopedJavaScriptTemplates(
				"template/partial/search.tmpl", `<form data-js-search data-scoped-script="static/js/components/search.js"></form>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/components/search.js"),
			),
		},
		{
			name:  "repeated component instances use one central emitter",
			files: []string{"static/js/components/search.js"},
			idea:  scopedJavaScriptIdea("static/js/components/search.js", "search", "Visitors submit the form; JavaScript is required because HTML, CSS, and the server cannot update results in place."),
			templates: scopedJavaScriptTemplates(
				"template/partial/search.tmpl", `<form data-js-search data-scoped-script="static/js/components/search.js"></form>
<form data-js-search data-scoped-script="static/js/components/search.js"></form>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/components/search.js"),
			),
		},
		{
			name:  "duplicate component script emissions are rejected",
			files: []string{"static/js/components/search.js"},
			idea:  scopedJavaScriptIdea("static/js/components/search.js", "search", "Visitors submit the form; JavaScript is required because HTML, CSS, and the server cannot update results in place."),
			templates: scopedJavaScriptTemplates(
				"template/partial/search.tmpl", `<form data-js-search data-scoped-script="static/js/components/search.js"></form>`,
				"template/partial/scripts.tmpl", `<script src="{{asset .BaseURL "/static/js/app.js" .BuildStamp}}" defer></script>
{{range .ScopedScripts}}<script src="{{asset $.BaseURL . $.BuildStamp}}" defer></script>{{end}}
<script src="{{asset .BaseURL "/static/js/components/search.js" .BuildStamp}}" defer></script>`,
			),
			wantRule: "javascript-script-emission",
		},
		{
			name:  "component partial must request its file",
			files: []string{"static/js/components/search.js"},
			idea:  scopedJavaScriptIdea("static/js/components/search.js", "search", "Visitors submit the form; JavaScript is required because HTML, CSS, and the server cannot update results in place."),
			templates: scopedJavaScriptTemplates(
				"template/partial/search.tmpl", `<form data-js-search></form>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/components/search.js"),
			),
			wantRule: "javascript-template-loading",
		},
		{
			name:   "IDEA row must name the matching scope",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-search", "Visitors pause refresh; JavaScript is required because HTML, CSS, and the server cannot refresh in place."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-feature-inventory",
		},
		{
			name:   "IDEA feature row needs an action and rationale",
			files:  []string{"static/js/pages/health.js"},
			idea:   scopedJavaScriptIdea("static/js/pages/health.js", "page-health", "Refresh behavior."),
			routes: []string{"/health"},
			templates: scopedJavaScriptTemplates(
				"template/page/health.tmpl", `<main class="page-health" data-scoped-script="static/js/pages/health.js"></main>`,
				"template/partial/scripts.tmpl", scopedJavaScriptEmitter("static/js/pages/health.js"),
			),
			wantRule: "javascript-feature-inventory",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := scopedJavaScriptMatrixDiagnostics(test.files, []byte(test.idea), test.templates, test.routes)
			if test.wantRule == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected scoped JavaScript diagnostics: %s", strings.Join(diagnostics, "; "))
				}
				return
			}
			for _, diagnostic := range diagnostics {
				if strings.Contains(diagnostic, "["+test.wantRule+"]") {
					if test.wantSite != "" && !strings.Contains(diagnostic, test.wantSite+" ["+test.wantRule+"]") {
						t.Fatalf("[%s] diagnostic lacks source location %q; got %s", test.wantRule, test.wantSite, diagnostic)
					}
					return
				}
			}
			t.Fatalf("missing [%s] diagnostic; got %s", test.wantRule, strings.Join(diagnostics, "; "))
		})
	}
}

func TestEmbeddedScopedJavaScriptFeatureMatrix(t *testing.T) {
	idea, err := os.ReadFile(filepath.Join(projectRoot(t), "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0)
	if err := fs.WalkDir(staticFiles, "static/js", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".js" {
			return nil
		}
		files = append(files, name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, diagnostic := range scopedJavaScriptMatrixDiagnostics(files, idea, webTemplateFiles, serverPageRouteRegistry) {
		t.Error(diagnostic)
	}
}

type scopedJavaScriptFeature struct {
	name        string
	scope       string
	description string
	line        int
}

func scopedJavaScriptMatrixDiagnostics(files []string, idea []byte, templates fs.FS, routes []string) []string {
	features := parseScopedJavaScriptFeatures(idea)
	usedFeatures := make(map[string]bool, len(features))
	diagnostics := make([]string, 0)
	for _, file := range files {
		directory, nameWithExt := path.Split(file)
		name := strings.TrimSuffix(nameWithExt, ".js")
		kind := strings.TrimSuffix(strings.TrimPrefix(directory, "static/js/"), "/")
		if kind != "pages" && kind != "components" {
			continue
		}
		feature, found := features[file]
		if !found {
			diagnostics = append(diagnostics, formatJavaScriptDiagnostic("IDEA.md", markdownSectionLine(idea, "### JavaScript features"), "javascript-feature-inventory", fmt.Sprintf("has no JavaScript feature row for %s", file)))
		} else {
			usedFeatures[file] = true
			if feature.line < 1 || !strings.EqualFold(feature.name, name) || !scopedJavaScriptScopeMatches(kind, name, feature.scope) || !scopedJavaScriptExplanationIsSubstantive(feature.description) {
				diagnostics = append(diagnostics, formatJavaScriptDiagnostic("IDEA.md", feature.line, "javascript-feature-inventory", fmt.Sprintf("row for %s must name its matching %s and explain a user action plus why HTML/CSS/server behavior cannot provide it", file, strings.TrimSuffix(kind, "s"))))
			}
		}
		if source, line, detail := scopedJavaScriptTargetDiagnostic(file, kind, name, feature, found, idea, templates, routes); detail != "" {
			diagnostics = append(diagnostics, formatJavaScriptDiagnostic(source, line, "javascript-scope-target", detail))
		}
		if source, line, detail := scopedJavaScriptTemplateLoad(file, kind, name, templates); detail != "" {
			diagnostics = append(diagnostics, formatJavaScriptDiagnostic(source, line, "javascript-template-loading", detail))
		}
		if source, line, detail := scopedJavaScriptEmissionDiagnostic(file, templates); detail != "" {
			diagnostics = append(diagnostics, formatJavaScriptDiagnostic(source, line, "javascript-script-emission", detail))
		}
	}
	for file, feature := range features {
		if !usedFeatures[file] {
			diagnostics = append(diagnostics, formatJavaScriptDiagnostic("IDEA.md", feature.line, "javascript-feature-file", fmt.Sprintf("declares scoped file %q without a matching file", file)))
		}
	}
	return diagnostics
}

func formatJavaScriptDiagnostic(file string, line int, rule, detail string) string {
	if line < 1 {
		line = 1
	}
	return fmt.Sprintf("%s:%d [%s] %s", file, line, rule, detail)
}

func markdownSectionLine(contents []byte, heading string) int {
	for lineNumber, line := range strings.Split(string(contents), "\n") {
		if strings.TrimSpace(line) == heading {
			return lineNumber + 1
		}
	}
	return 1
}

func parseScopedJavaScriptFeatures(idea []byte) map[string]scopedJavaScriptFeature {
	features := make(map[string]scopedJavaScriptFeature)
	inSection := false
	filePattern := regexp.MustCompile(`static/js/(?:pages|components)/[A-Za-z0-9_-]+\.js`)
	for lineNumber, line := range strings.Split(string(idea), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			inSection = trimmed == "### JavaScript features"
			continue
		}
		if !inSection || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := strings.Split(trimmed, "|")
		if len(cells) < 6 {
			continue
		}
		matches := filePattern.FindAllString(strings.TrimSpace(cells[2]), -1)
		if len(matches) != 1 || strings.TrimSpace(cells[1]) == "" || strings.TrimSpace(cells[3]) == "" || strings.TrimSpace(cells[4]) == "" {
			continue
		}
		file := matches[0]
		name := strings.TrimSuffix(path.Base(file), ".js")
		features[file] = scopedJavaScriptFeature{name: name, scope: strings.TrimSpace(cells[3]), description: strings.TrimSpace(cells[4]), line: lineNumber + 1}
	}
	return features
}

func scopedJavaScriptScopeMatches(kind, name, scope string) bool {
	scope = strings.ToLower(strings.Trim(strings.TrimSpace(scope), "`"))
	name = strings.ToLower(name)
	if kind == "pages" {
		return strings.Contains(scope, "page-"+name) || strings.Contains(scope, "/"+name)
	}
	return strings.Contains(scope, name)
}

func scopedJavaScriptExplanationIsSubstantive(description string) bool {
	description = strings.ToLower(description)
	if !strings.Contains(description, "javascript") || !strings.Contains(description, "html") || !strings.Contains(description, "css") || !strings.Contains(description, "server") {
		return false
	}
	action := false
	for _, word := range []string{"user", "visitor", "click", "pause", "resume", "submit", "select", "activate", "choose", "request"} {
		if strings.Contains(description, word) {
			action = true
			break
		}
	}
	rationale := false
	for _, word := range []string{"cannot", "required", "requires", "needs", "not possible", "only javascript"} {
		if strings.Contains(description, word) {
			rationale = true
			break
		}
	}
	return action && rationale
}

func scopedJavaScriptTargetDiagnostic(file, kind, name string, feature scopedJavaScriptFeature, hasFeature bool, idea []byte, templates fs.FS, routes []string) (string, int, string) {
	if kind == "pages" {
		routeExists := false
		for _, route := range routes {
			if path.Base(strings.TrimSuffix(route, "/")) == name {
				routeExists = true
				break
			}
		}
		if !routeExists {
			if hasFeature {
				return "IDEA.md", feature.line, fmt.Sprintf("declared page %q has no matching registered route", name)
			}
			return file, 1, fmt.Sprintf("has no matching registered page %q", name)
		}
		templateName := "template/page/" + name + ".tmpl"
		data, err := fs.ReadFile(templates, templateName)
		if err != nil {
			if hasFeature {
				return "IDEA.md", feature.line, fmt.Sprintf("declared page %q has no matching page template", name)
			}
			return templateName, 1, fmt.Sprintf("page template for %q is missing", name)
		}
		if !strings.Contains(string(data), "page-"+name) {
			return templateName, templateAnchorLine(data, "page-"+name), fmt.Sprintf("template does not identify the %q page", name)
		}
		return "", 0, ""
	}
	if _, err := fs.Stat(templates, "template/partial/"+name+".tmpl"); err == nil {
		return "", 0, ""
	}
	if ideaUIComponentLine(idea, name) > 0 {
		return "", 0, ""
	}
	if hasFeature {
		return "IDEA.md", feature.line, fmt.Sprintf("declared component %q has no matching template or IDEA.md component row", name)
	}
	return "IDEA.md", markdownSectionLine(idea, "### UI components"), fmt.Sprintf("has no matching component %q in templates or IDEA.md", name)
}

func ideaUIComponentLine(idea []byte, name string) int {
	inSection := false
	for lineNumber, line := range strings.Split(string(idea), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			inSection = trimmed == "### UI components"
			continue
		}
		if inSection && strings.HasPrefix(trimmed, "|") && strings.Contains(strings.ToLower(trimmed), strings.ToLower(name)) {
			return lineNumber + 1
		}
	}
	return 0
}

func templateAnchorLine(source []byte, marker string) int {
	if offset := strings.Index(string(source), marker); offset >= 0 {
		return sourceLine(source, offset)
	}
	return 1
}

func scopedJavaScriptTemplateLoad(file, kind, name string, templates fs.FS) (string, int, string) {
	ownerTemplate := "template/page/" + name + ".tmpl"
	if kind == "components" {
		ownerTemplate = "template/partial/" + name + ".tmpl"
	}
	data, err := fs.ReadFile(templates, ownerTemplate)
	if err != nil {
		return ownerTemplate, 1, "owner template is missing"
	}
	if scopedJavaScriptTemplateReference(data, file) {
		return "", 0, ""
	}
	return ownerTemplate, templateAnchorLine(data, "page-"+name), "does not request its scoped JavaScript file"
}

func scopedJavaScriptTemplateReference(data []byte, file string) bool {
	comment := regexp.MustCompile(`(?s)<!--.*?-->|\{\{-?\s*/\*.*?\*/\s*-?\}\}`)
	withoutComments := comment.ReplaceAllFunc(data, func(match []byte) []byte {
		clean := bytes.Clone(match)
		for index, value := range clean {
			if value != '\n' && value != '\r' {
				clean[index] = ' '
			}
		}
		return clean
	})
	path := regexp.QuoteMeta(file)
	for _, quote := range []string{`"`, `'`} {
		pattern := regexp.MustCompile(`(?is)<[a-z][^>]*\bdata-scoped-script\s*=\s*` + quote + path + quote + `(?:\s|/?>)`)
		if pattern.Match(withoutComments) {
			return true
		}
	}
	return false
}

func scopedJavaScriptEmissionDiagnostic(file string, templates fs.FS) (string, int, string) {
	const scriptsPath = "template/partial/scripts.tmpl"
	scripts, err := fs.ReadFile(templates, "template/partial/scripts.tmpl")
	if err != nil {
		return scriptsPath, 1, "shared scripts partial is missing"
	}
	source := string(scripts)
	appOffset := strings.Index(source, "/static/js/app.js")
	if appOffset < 0 || strings.Count(source, "/static/js/app.js") != 1 {
		if appOffset < 0 {
			return scriptsPath, 1, "shared scripts partial must emit app.js exactly once"
		}
		return scriptsPath, sourceLine(scripts, strings.LastIndex(source, "/static/js/app.js")), "shared scripts partial emits app.js more than once"
	}
	if offset := strings.Index(source, file); offset >= 0 {
		return scriptsPath, sourceLine(scripts, offset), "scoped script must be emitted by the shared loop"
	}
	loopPattern := regexp.MustCompile(`\{\{range\b[^}]*\}\}`)
	loops := loopPattern.FindAllStringIndex(source, -1)
	if len(loops) != 1 {
		if len(loops) > 1 {
			return scriptsPath, sourceLine(scripts, loops[1][0]), "shared scripts partial has more than one scoped-script emitter"
		}
		return scriptsPath, sourceLine(scripts, appOffset), "shared scripts partial must emit scoped scripts after app.js"
	}
	loopOffset := loops[0][0]
	if loopOffset < appOffset {
		return scriptsPath, sourceLine(scripts, loopOffset), "scoped-script emitter must follow app.js"
	}
	if strings.Count(source, "<script") != 2 {
		if count := strings.Count(source, "<script"); count > 2 {
			extraOffset := strings.Index(source[strings.Index(source, "<script")+1:], "<script")
			if extraOffset >= 0 {
				extraOffset += strings.Index(source, "<script") + 1
				return scriptsPath, sourceLine(scripts, extraOffset), "shared scripts partial must emit only app.js and the scoped-script loop"
			}
		}
		return scriptsPath, sourceLine(scripts, loopOffset), "shared scripts partial must emit app.js and one scoped-script loop"
	}
	loopEnd := strings.Index(source[loops[0][1]:], "{{end}}")
	loopBody := ""
	if loopEnd >= 0 {
		loopBody = source[loops[0][1] : loops[0][1]+loopEnd]
	}
	if loopEnd < 0 || !strings.Contains(loopBody, "<script") || !strings.Contains(loopBody, "src=") || !strings.Contains(loopBody, "defer") {
		return scriptsPath, sourceLine(scripts, loopOffset), "scoped loop must emit one deferred external script"
	}
	if offset := strings.Index(source, "/static/js/"+path.Base(file)); offset >= 0 {
		return scriptsPath, sourceLine(scripts, offset), "scoped script must be emitted by the shared loop"
	}
	return "", 0, ""
}

func scopedJavaScriptIdea(file, scope, description string) string {
	return "### JavaScript features\n| Feature | File | Page or component | User action and why HTML/CSS cannot do it |\n|---|---|---|---|\n| Test behavior | `" + file + "` | `" + scope + "` | " + description + " |\n"
}

func scopedJavaScriptEmitter(file string) string {
	return `<script src="{{asset .BaseURL "/static/js/app.js" .BuildStamp}}" defer></script>
{{range .ScopedScripts}}<script src="{{asset $.BaseURL . $.BuildStamp}}" defer></script>{{end}}`
}

func scopedJavaScriptTemplates(pathsAndBodies ...string) fstest.MapFS {
	files := make(fstest.MapFS, len(pathsAndBodies)/2)
	for index := 0; index+1 < len(pathsAndBodies); index += 2 {
		files[pathsAndBodies[index]] = &fstest.MapFile{Data: []byte(pathsAndBodies[index+1])}
	}
	return files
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
		media    string
	}{
		{name: "dark", selector: ":root"},
		{name: "light", selector: "html.theme-light, .gallery-preview.theme-light"},
		{name: "automatic light", selector: "html.theme-auto, .gallery-preview.theme-auto", media: "light"},
		{name: "automatic dark", selector: "html.theme-auto, .gallery-preview.theme-auto", media: "dark"},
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
		var variables map[string]string
		var err error
		if theme.media != "" {
			variables, err = cssThemeVariablesForPreference(string(common), theme.selector, theme.media)
		} else {
			variables, err = cssThemeVariables(string(common), theme.selector)
		}
		if err != nil {
			t.Fatalf("%s", themeContrastDiagnostic(common, theme.name, theme.selector, theme.media, "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
		}
		for _, pair := range pairs {
			foreground, err := resolveThemeColor(variables, pair.foreground, "", make(map[string]bool))
			if err != nil {
				t.Errorf("%s", themeContrastDiagnostic(common, theme.name, theme.selector, theme.media, pair.foreground, fmt.Sprintf("foreground: %v", err)))
				continue
			}
			background, err := resolveThemeColor(variables, pair.background, pair.base, make(map[string]bool))
			if err != nil {
				t.Errorf("%s", themeContrastDiagnostic(common, theme.name, theme.selector, theme.media, pair.background, fmt.Sprintf("background: %v", err)))
				continue
			}
			if ratio := cssContrastRatio(foreground, background); ratio < pair.minimum {
				t.Errorf("%s", themeContrastDiagnostic(common, theme.name, theme.selector, theme.media, pair.foreground, fmt.Sprintf("contrast %s on %s is %.2f:1, want at least %.1f:1", pair.foreground, pair.background, ratio, pair.minimum)))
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

func themeContrastDiagnostic(source []byte, theme, selector, media, property, message string) string {
	return themeRuleDiagnostic(source, "theme-contrast", theme, selector, media, property, message)
}

func themeRuleDiagnostic(source []byte, rule, theme, selector, media, property, message string) string {
	start := 0
	if media != "" {
		condition := "@media (prefers-color-scheme: " + media + ")"
		if offset := strings.Index(string(source), condition); offset >= 0 {
			start = offset + len(condition)
		}
	}
	selectorOffset := strings.Index(string(source[start:]), selector)
	if selectorOffset >= 0 {
		propertyOffset := regexp.MustCompile(regexp.QuoteMeta(property) + `\s*:`).FindIndex(source[start+selectorOffset:])
		if propertyOffset != nil {
			return fmt.Sprintf("static/css/common.css:%d [%s] %s theme %s", sourceLine(source, start+selectorOffset+propertyOffset[0]), rule, theme, message)
		}
	}
	return fmt.Sprintf("static/css/common.css:%d [%s] %s theme %s", cssPropertyLine(source, property), rule, theme, message)
}

func TestThemeContrastDiagnosticsIncludeFileLineAndRule(t *testing.T) {
	source := []byte(":root {\n  --color-text: var(--text-alias);\n  --text-alias: #111111;\n  --color-bg: #111111;\n}\nhtml.theme-light {\n  --color-text: var(--text-alias);\n  --text-alias: #eeeeee;\n  --color-bg: #eeeeee;\n}\n@media (prefers-color-scheme: light) {\nhtml.theme-auto {\n  --color-text: var(--text-alias);\n  --text-alias: #222222;\n  --color-bg: #222222;\n}\n}\n@media (prefers-color-scheme: dark) {\nhtml.theme-auto {\n  --color-text: var(--text-alias);\n  --text-alias: #333333;\n  --color-bg: #333333;\n}\n}\n")
	for _, test := range []struct {
		name     string
		selector string
		media    string
		line     int
	}{
		{name: "dark", selector: ":root", line: 2},
		{name: "light", selector: "html.theme-light", line: 7},
		{name: "automatic light", selector: "html.theme-auto", media: "light", line: 13},
		{name: "automatic dark", selector: "html.theme-auto", media: "dark", line: 20},
	} {
		variables, err := cssThemeVariables(string(source), test.selector)
		if test.media != "" {
			variables, err = cssThemeVariablesForPreference(string(source), test.selector, test.media)
		}
		if err != nil {
			t.Fatalf("read %s fixture variables: %v", test.name, err)
		}
		foreground, err := resolveThemeColor(variables, "--color-text", "", make(map[string]bool))
		if err != nil {
			t.Fatalf("resolve %s foreground alias: %v", test.name, err)
		}
		background, err := resolveThemeColor(variables, "--color-bg", "", make(map[string]bool))
		if err != nil {
			t.Fatalf("resolve %s background alias: %v", test.name, err)
		}
		ratio := cssContrastRatio(foreground, background)
		if ratio >= 4.5 {
			t.Fatalf("%s fixture contrast = %.2f:1, want a failing contrast fixture", test.name, ratio)
		}
		diagnostic := themeContrastDiagnostic(source, test.name, test.selector, test.media, "--color-text", fmt.Sprintf("contrast is %.2f:1", ratio))
		want := fmt.Sprintf("static/css/common.css:%d [theme-contrast] %s theme", test.line, test.name)
		if !strings.HasPrefix(diagnostic, want) {
			t.Fatalf("%s diagnostic = %q, want file:line and rule", test.name, diagnostic)
		}
	}
}

func TestSharedCSSThemeColorsMirrorGoPalette(t *testing.T) {
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	palettes := []struct {
		name     string
		selector string
		media    string
		palette  theme.ThemePalette
	}{
		{name: "dark", selector: ":root", palette: theme.ThemePaletteDark},
		{name: "light", selector: "html.theme-light, .gallery-preview.theme-light", palette: theme.ThemePaletteLight},
		{name: "automatic light", selector: "html.theme-auto, .gallery-preview.theme-auto", media: "light", palette: theme.ThemePaletteLight},
		{name: "automatic dark", selector: "html.theme-auto, .gallery-preview.theme-auto", media: "dark", palette: theme.ThemePaletteDark},
	}
	for _, item := range palettes {
		var variables map[string]string
		var err error
		if item.media != "" {
			variables, err = cssThemeVariablesForPreference(string(common), item.selector, item.media)
		} else {
			variables, err = cssThemeVariables(string(common), item.selector)
		}
		if err != nil {
			t.Fatalf("%s", themeRuleDiagnostic(common, "palette-parity", item.name, item.selector, item.media, "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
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
				t.Errorf("%s", themeRuleDiagnostic(common, "palette-parity", item.name, item.selector, item.media, property, fmt.Sprintf("%s = %q, want Go palette value %q", property, got, expected)))
			}
		}
	}
}

func TestAutomaticThemeMatchesExplicitThemeForBothPreferences(t *testing.T) {
	common, err := staticFiles.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	dark, err := cssThemeVariables(string(common), ":root")
	if err != nil {
		t.Fatal(themeRuleDiagnostic(common, "automatic-theme-parity", "dark", ":root", "", "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
	}
	light, err := cssThemeVariables(string(common), "html.theme-light, .gallery-preview.theme-light")
	if err != nil {
		t.Fatal(themeRuleDiagnostic(common, "automatic-theme-parity", "light", "html.theme-light, .gallery-preview.theme-light", "", "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
	}
	autoLight, err := cssThemeVariablesForPreference(string(common), "html.theme-auto, .gallery-preview.theme-auto", "light")
	if err != nil {
		t.Fatal(themeRuleDiagnostic(common, "automatic-theme-parity", "automatic light", "html.theme-auto, .gallery-preview.theme-auto", "light", "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
	}
	autoDark, err := cssThemeVariablesForPreference(string(common), "html.theme-auto, .gallery-preview.theme-auto", "dark")
	if err != nil {
		t.Fatal(themeRuleDiagnostic(common, "automatic-theme-parity", "automatic dark", "html.theme-auto, .gallery-preview.theme-auto", "dark", "--color-text", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
	}
	for property, value := range light {
		if strings.HasPrefix(property, "--color-") && autoLight[property] != value {
			t.Errorf("%s", themeRuleDiagnostic(common, "automatic-theme-parity", "automatic light", "html.theme-auto, .gallery-preview.theme-auto", "light", property, fmt.Sprintf("%s = %q, want explicit light value %q", property, autoLight[property], value)))
		}
	}
	for property, value := range dark {
		if strings.HasPrefix(property, "--color-") && autoDark[property] != value {
			t.Errorf("%s", themeRuleDiagnostic(common, "automatic-theme-parity", "automatic dark", "html.theme-auto, .gallery-preview.theme-auto", "dark", property, fmt.Sprintf("%s = %q, want explicit dark value %q", property, autoDark[property], value)))
		}
	}
	for _, check := range []struct {
		name     string
		selector string
		want     string
	}{
		{name: "dark", selector: "html.theme-dark, .gallery-preview.theme-dark", want: "dark"},
		{name: "light", selector: "html.theme-light, .gallery-preview.theme-light", want: "light"},
	} {
		got, ok := cssRulePropertyValue(string(common), check.selector, "color-scheme")
		if !ok || got != check.want {
			t.Errorf("%s", themeRuleDiagnostic(common, "color-scheme", check.name, check.selector, "", "color-scheme", fmt.Sprintf("color-scheme = %q, want %q", got, check.want)))
		}
	}
	for _, preference := range []string{"light", "dark"} {
		variables, err := cssThemeVariablesForPreference(string(common), "html.theme-auto, .gallery-preview.theme-auto", preference)
		if err != nil {
			t.Fatal(themeRuleDiagnostic(common, "color-scheme", "automatic "+preference, "html.theme-auto, .gallery-preview.theme-auto", preference, "color-scheme", fmt.Sprintf("cannot read theme CSS tokens: %v", err)))
		}
		want := preference
		if got := variables["color-scheme"]; got != want {
			t.Errorf("%s", themeRuleDiagnostic(common, "color-scheme", "automatic "+preference, "html.theme-auto, .gallery-preview.theme-auto", preference, "color-scheme", fmt.Sprintf("preference color-scheme = %q, want %q", got, want)))
		}
	}
	if got, ok := cssRulePropertyValue(string(common), ":root", "color-scheme"); !ok || got != "dark" {
		t.Errorf("%s", themeRuleDiagnostic(common, "color-scheme", "dark fallback", ":root", "", "color-scheme", fmt.Sprintf("color-scheme = %q, want dark", got)))
	}
}

func cssThemeVariablesForPreference(stylesheet, selector, preference string) (map[string]string, error) {
	if preference != "light" && preference != "dark" {
		return nil, fmt.Errorf("unsupported color-scheme preference %q", preference)
	}
	variables, err := cssThemeVariables(stylesheet, ":root")
	if err != nil {
		return nil, err
	}
	if colorScheme, ok := cssRulePropertyValue(stylesheet, ":root", "color-scheme"); ok {
		variables["color-scheme"] = colorScheme
	}
	condition := "@media (prefers-color-scheme: " + preference + ")"
	mediaStart := strings.Index(stylesheet, condition)
	if mediaStart < 0 {
		return variables, nil
	}
	mediaBody, err := cssBalancedBlock(stylesheet, mediaStart+strings.IndexByte(stylesheet[mediaStart:], '{'))
	if err != nil {
		return nil, err
	}
	if !strings.Contains(mediaBody, selector+" {") {
		return variables, nil
	}
	overrides, err := cssThemeVariables(mediaBody, selector)
	if err != nil {
		return nil, err
	}
	for property, value := range overrides {
		variables[property] = value
	}
	if colorScheme, ok := cssRulePropertyValue(mediaBody, selector, "color-scheme"); ok {
		variables["color-scheme"] = colorScheme
	}
	return variables, nil
}

func cssBalancedBlock(source string, openingBrace int) (string, error) {
	if openingBrace < 0 || openingBrace >= len(source) || source[openingBrace] != '{' {
		return "", fmt.Errorf("CSS block has no opening brace")
	}
	depth := 1
	for i := openingBrace + 1; i < len(source); i++ {
		switch source[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return source[openingBrace+1 : i], nil
			}
		}
	}
	return "", fmt.Errorf("CSS block is unclosed")
}

func cssRulePropertyValue(stylesheet, selector, property string) (string, bool) {
	start := strings.Index(stylesheet, selector+" {")
	if start < 0 {
		return "", false
	}
	end := strings.IndexByte(stylesheet[start:], '}')
	if end < 0 {
		return "", false
	}
	block := stylesheet[start : start+end]
	pattern := regexp.MustCompile(`(?m)(?:^|[;{])\s*` + regexp.QuoteMeta(property) + `\s*:\s*([^;\n}]+)`)
	match := pattern.FindStringSubmatch(block)
	if len(match) != 2 {
		return "", false
	}
	return strings.TrimSpace(match[1]), true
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
			t.Errorf("%s:%d [%s] %s", name, violation.line, violation.rule, violation.message)
		}
		content := string(data)
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		for {
			grammar, _, value := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) {
					return fmt.Errorf("%s:%d [css-parse] CSS parse error: %w", name, sourceLine(data, parser.Offset()), err)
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
			t.Errorf("%s:%d [forbidden-visual-pattern] contains forbidden CSS %q", name, sourceLine(data, match[0]), strings.TrimSpace(content[match[0]:match[1]]))
		}
		return nil
	}); err != nil {
		t.Fatalf("check CSS layer order and forbidden patterns: %v", err)
	}
	reducedMotionBlocks = len(reducedMotionLocations)
	printBlocks = len(printLocations)
	if reducedMotionBlocks != 1 {
		t.Error(cssRequiredBlockDiagnostic("reduced-motion", reducedMotionLocations, reducedMotionBlocks))
	}
	if printBlocks != 1 {
		t.Error(cssRequiredBlockDiagnostic("print", printLocations, printBlocks))
	}
}

func cssRequiredBlockDiagnostic(rule string, locations []string, count int) string {
	location := strings.Join(locations, ", ")
	if location == "" {
		location = "static/css/common.css:1"
	}
	return fmt.Sprintf("%s [%s] found %d blocks, want exactly one", location, "required-"+rule, count)
}

func cssStylesheetHeaderViolations(name string, source []byte) []cssMediaViolation {
	violations := make([]cssMediaViolation, 0, 2)
	if !allowedHandwrittenStylesheet(name) {
		violations = append(violations, cssMediaViolation{
			line:    1,
			rule:    "stylesheet-file",
			message: "stylesheet filename is outside the documented hand-written file list",
		})
	}
	content := strings.TrimSpace(string(source))
	if path.Base(name) != "common.css" {
		if !strings.HasPrefix(content, "@layer ") {
			violations = append(violations, cssMediaViolation{
				line:    1,
				rule:    "stylesheet-layer",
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
			rule:    "layer-order",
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

func checkCSSDeclaration(t *testing.T, stylesheet string, source []byte, parser *css.Parser, layer string, printOverride, importantOverride, forcedColorsOverride bool, selectors []string, property []byte) {
	t.Helper()
	location := fmt.Sprintf("%s:%d", stylesheet, sourceLine(source, parser.Offset()))
	propertyName := strings.ToLower(strings.TrimSpace(string(property)))
	value := cssTokensString(parser.Values())
	if propertyName == "transition" && hasAllTransition(value) {
		t.Errorf("%s [forbidden-visual-pattern] uses forbidden transition: all", location)
	}
	if !validCSSPropertyDirection(propertyName, value) {
		if strings.Contains(propertyName, "inline-size") || strings.Contains(propertyName, "block-size") {
			t.Errorf("%s [physical-sizing] uses forbidden logical sizing property %q; sizing must use width, height, or their min/max forms", location, propertyName)
		} else {
			t.Errorf("%s [logical-direction] declares direction-dependent property %q with a physical direction; use its logical form", location, propertyName)
		}
	}
	selector := ""
	if len(selectors) > 0 {
		selector = selectors[len(selectors)-1]
	}
	if cssImportant.MatchString(value) && (layer != "utilities" || !importantOverride) {
		t.Errorf("%s [important-placement] uses !important outside an allowed override (%s %s)", location, selector, propertyName)
	}
	if propertyName == "box-shadow" && cssFlatControlGlowShadow(selector, value) {
		t.Errorf("%s [flat-control-shadow] adds a palette-colored glow to a flat control (%s)", location, selector)
	}
	if cssMovesElementOnHoverOrFocus(propertyName, selector) {
		t.Errorf("%s [hover-focus-movement] uses %s to move an element in a hover or focus rule (%s)", location, propertyName, selector)
	}
	if layer != "tokens" && tokenBoundProperty(propertyName) && (hasUnboundTokenValue(value) || propertyName == "font-size" && hasLiteralFontSizeNumber(value)) &&
		!isAllowedPrintColor(printOverride, value) && !isAllowedCSSDimension(propertyName, selector, value) {
		t.Errorf("%s [token-bound-values] writes a literal %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && !tokenBoundProperty(propertyName) && hasUnboundCSSDimension(value) &&
		!isAllowedCSSDimension(propertyName, selector, value) {
		t.Errorf("%s [token-bound-dimensions] writes a literal dimension in %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && hasUnboundCSSDuration(value) {
		t.Errorf("%s [token-bound-duration] writes literal %s value %q outside tokens", location, propertyName, value)
	}
	if layer != "tokens" && (hasLiteralColor(value) || hasNamedColor(propertyName, value)) && !isAllowedPrintColor(printOverride, value) {
		t.Errorf("%s [token-bound-colors] writes a literal color outside tokens: %s: %s", location, propertyName, value)
	}
	if hasUnscopedCSSSystemColor(value, forcedColorsOverride) {
		t.Errorf("%s [forced-colors-only] uses a system color outside @media (forced-colors: active): %s: %s", location, propertyName, value)
	}
}

func hasLiteralFontSizeNumber(value string) bool {
	value = strings.TrimSpace(string(stripCSSComments([]byte(value))))
	number, err := strconv.ParseFloat(value, 64)
	return err == nil && number != 0
}

func hasAllTransition(value string) bool {
	value = string(stripCSSComments([]byte(value)))
	for _, transition := range strings.Split(value, ",") {
		fields := strings.Fields(strings.TrimSpace(transition))
		if len(fields) > 0 && strings.EqualFold(fields[0], "all") {
			return true
		}
	}
	return false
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
	for _, diagnostic := range cssRulesetDiagnostics(stylesheet, source, offset, layer, selector) {
		t.Error(diagnostic)
	}
}

type cssRuleViolation struct {
	rule    string
	message string
}

func cssRulesetDiagnostics(stylesheet string, source []byte, offset int, layer, selector string) []string {
	location := fmt.Sprintf("%s:%d", stylesheet, sourceLine(source, offset))
	diagnostics := make([]string, 0)
	if layer == "tokens" && !cssTokensLayerFileAllowed(stylesheet) {
		diagnostics = append(diagnostics, fmt.Sprintf("%s [token-layer-location] tokens may be defined only in common.css or generated runtime.css", location))
	}
	for _, violation := range cssRulesetViolations(layer, selector) {
		diagnostics = append(diagnostics, fmt.Sprintf("%s [%s] %s", location, violation.rule, violation.message))
	}
	return diagnostics
}

func cssTokensLayerFileAllowed(stylesheet string) bool {
	return stylesheet == "static/css/common.css" || stylesheet == "static/css/runtime.css"
}

func cssRulesetViolations(layer, selector string) []cssRuleViolation {
	var violations []cssRuleViolation
	if layer == "" {
		violations = append(violations, cssRuleViolation{rule: "cascade-layer", message: fmt.Sprintf("has rule outside a cascade layer (selector %q)", selector)})
	} else if !validCSSLayer(layer) {
		violations = append(violations, cssRuleViolation{rule: "cascade-layer", message: fmt.Sprintf("uses undocumented cascade layer %q (selector %q)", layer, selector)})
	}
	if containsCSSIDSelector(selector) {
		violations = append(violations, cssRuleViolation{rule: "no-id-selectors", message: fmt.Sprintf("uses an ID selector %q", selector)})
	}
	if layer == "components" {
		for _, part := range splitCSSSelectorList(selector) {
			part = strings.TrimSpace(part)
			if cssSpecificityExceeds(part, 0, 4, 1) {
				violations = append(violations, cssRuleViolation{rule: "component-specificity", message: fmt.Sprintf("component selector %q exceeds specificity (0,4,1)", part)})
			}
			if componentSelectorUsesForeignClass(part) {
				violations = append(violations, cssRuleViolation{rule: "component-ownership", message: fmt.Sprintf("component selector %q styles a class owned by another component", part)})
			}
			if bareElementDescendant(part) {
				violations = append(violations, cssRuleViolation{rule: "component-descendant", message: fmt.Sprintf("component selector %q has a bare-element descendant under a foreign component", part)})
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
				rule:    "required-css-declaration",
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
		wantRule string
	}{
		{name: "empty unlayered rule", selector: ".empty", wantRule: "cascade-layer"},
		{name: "empty undocumented layer", layer: "overrides", selector: ".empty", wantRule: "cascade-layer"},
		{name: "empty ID rule", layer: "base", selector: "#empty", wantRule: "no-id-selectors"},
		{name: "functional ID rule", layer: "base", selector: ".item:not(#empty)", wantRule: "no-id-selectors"},
		{name: "hash in attribute string", layer: "base", selector: `[href="#section"]`},
		{name: "empty over-specific component", layer: "components", selector: ".a.b.c.d.e", wantRule: "component-specificity"},
		{name: "foreign component class", layer: "components", selector: ".btn .input", wantRule: "component-ownership"},
		{name: "bare element under foreign component", layer: "components", selector: ".section-card h2", wantRule: "component-descendant"},
		{name: "layered valid empty rule", layer: "components", selector: ".empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := []byte(".before {}\n" + test.selector + " {}\n")
			diagnostics := cssRulesetDiagnostics("static/css/components.css", source, strings.Index(string(source), test.selector), test.layer, test.selector)
			if test.wantRule == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("cssRulesetDiagnostics() = %v, want no violations", diagnostics)
				}
				return
			}
			if len(diagnostics) == 0 || !strings.Contains(diagnostics[0], "static/css/components.css:2 ["+test.wantRule+"]") {
				t.Fatalf("cssRulesetDiagnostics() = %v, want file:line and rule %q", diagnostics, test.wantRule)
			}
		})
	}
}

func TestCSSTokensLayerIsLimitedToCanonicalFiles(t *testing.T) {
	for _, stylesheet := range []string{"static/css/common.css", "static/css/runtime.css"} {
		if !cssTokensLayerFileAllowed(stylesheet) {
			t.Errorf("cssTokensLayerFileAllowed(%q) = false, want true", stylesheet)
		}
	}
	for _, stylesheet := range []string{"static/css/components.css", "static/css/public.css", "static/css/admin.css"} {
		if cssTokensLayerFileAllowed(stylesheet) {
			t.Errorf("cssTokensLayerFileAllowed(%q) = true, want false", stylesheet)
		}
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
		t.Fatalf("embedded reset layer violates the CSS contract: %s", formatCSSMediaViolations("static/css/common.css", violations))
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
			t.Fatalf("reset gate did not report %q: %s", test.want, formatCSSMediaViolations("static/css/common.css", violations))
		})
	}
	if violations := cssLayerDeclarationViolations(valid, "reset", "*", required); len(violations) != 0 {
		t.Fatalf("valid reset layer was rejected: %s", formatCSSMediaViolations("static/css/common.css", violations))
	}
}

func formatCSSMediaViolations(name string, violations []cssMediaViolation) string {
	diagnostics := make([]string, 0, len(violations))
	for _, violation := range violations {
		diagnostics = append(diagnostics, fmt.Sprintf("%s:%d [%s] %s", name, violation.line, violation.rule, violation.message))
	}
	return strings.Join(diagnostics, "; ")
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

var literalColor = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|device-cmyk)\s*\()`)

func hasLiteralColor(value string) bool {
	return literalColor.MatchString(value)
}

func TestLiteralColorFunctionsAreRejected(t *testing.T) {
	for _, value := range []string{
		"rgb(10 20 30)",
		"hsl(210 50% 40%)",
		"hwb(210 10% 20%)",
		"lab(50% 20 30)",
		"lch(50% 40 30)",
		"oklab(50% 0.1 0.1)",
		"oklch(50% 0.1 30)",
		"color(display-p3 1 0 0)",
		"device-cmyk(0 1 1 0)",
	} {
		if !hasLiteralColor(value) {
			t.Errorf("hasLiteralColor(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		"color-mix(in srgb, var(--color-primary) 88%, var(--color-text))",
		"var(--color-primary)",
		"currentColor",
	} {
		if hasLiteralColor(value) {
			t.Errorf("hasLiteralColor(%q) = true, want false", value)
		}
	}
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

func TestCSSLiteralUnitlessFontSizesRequireTokens(t *testing.T) {
	for _, value := range []string{"1.2", "14", "-0.5"} {
		if !hasLiteralFontSizeNumber(value) {
			t.Errorf("hasLiteralFontSizeNumber(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"0", "var(--font-size-sm)", "1.2rem", "medium"} {
		if hasLiteralFontSizeNumber(value) {
			t.Errorf("hasLiteralFontSizeNumber(%q) = true, want false", value)
		}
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
		{property: "filter", value: "drop-shadow(0 0 4px red)"},
		{property: "text-decoration", value: "underline red"},
		{property: "text-emphasis", value: "filled red"},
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
		property != "box-shadow" && property != "text-shadow" && property != "filter" &&
		property != "text-decoration" && property != "text-emphasis" && !strings.Contains(property, "-color") {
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
