package server

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

func TestEmbeddedStylesheetsMeetArchitectureConstraints(t *testing.T) {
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
				if strings.HasPrefix(atRule, "@media") && strings.Contains(atRule, "print") {
					printOverride = true
				}
				if strings.HasPrefix(atRule, "@media") && (strings.Contains(atRule, "print") || strings.Contains(atRule, "prefers-reduced-motion")) {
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
				selectors = append(selectors, strings.TrimSpace(string(value)+cssTokensString(parser.Values())))
			case css.EndRulesetGrammar:
				if len(selectors) > 0 {
					selectors = selectors[:len(selectors)-1]
				}
			case css.DeclarationGrammar, css.CustomPropertyGrammar:
				checkCSSDeclaration(t, stylesheet, parser, layer, printOverride, importantOverride, selectors, value)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("parse embedded stylesheets: %v", err)
	}
}

var cssImportant = regexp.MustCompile(`(?i)!\s*important\b`)

func checkCSSDeclaration(t *testing.T, stylesheet string, parser *css.Parser, layer string, printOverride, importantOverride bool, selectors []string, property []byte) {
	t.Helper()
	propertyName := strings.ToLower(strings.TrimSpace(string(property)))
	value := cssTokensString(parser.Values())
	if !validCSSPropertyDirection(propertyName, value) {
		t.Errorf("%s declares direction-dependent property %q with a physical direction; use its logical form", stylesheet, propertyName)
	}
	selector := ""
	if len(selectors) > 0 {
		selector = selectors[len(selectors)-1]
	}
	if layer == "" {
		t.Errorf("%s has declaration %q outside a cascade layer (selector %q)", stylesheet, propertyName, selector)
	}
	if cssImportant.MatchString(value) && (layer != "utilities" || !importantOverride) {
		t.Errorf("%s uses !important outside an allowed override (%s %s)", stylesheet, selector, propertyName)
	}
	if strings.Contains(selector, "#") {
		t.Errorf("%s uses an ID selector %q", stylesheet, selector)
	}
	if layer == "components" {
		for _, part := range strings.Split(selector, ",") {
			ids, classes, elements := cssSpecificity(strings.TrimSpace(part))
			if ids > 0 || classes > 4 || (classes == 4 && elements > 1) {
				t.Errorf("%s component selector %q exceeds specificity (0,4,1)", stylesheet, part)
			}
			if bareElementDescendant(part) {
				t.Errorf("%s component selector %q has a bare-element descendant under a foreign component", stylesheet, part)
			}
		}
	}
	if tokenBoundProperty(propertyName) && layer != "tokens" && hasUnboundTokenValue(value) && !isAllowedPrintColor(printOverride, value) {
		t.Errorf("%s writes literal %s value %q outside tokens", stylesheet, propertyName, value)
	}
	if layer != "tokens" && (hasLiteralColor(value) || hasNamedColor(propertyName, value)) && !isAllowedPrintColor(printOverride, value) {
		t.Errorf("%s writes a literal color outside tokens: %s: %s", stylesheet, propertyName, value)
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
	if (property == "text-align" || property == "float" || property == "clear") && (strings.TrimSpace(strings.ToLower(value)) == "left" || strings.TrimSpace(strings.ToLower(value)) == "right") {
		return false
	}
	return true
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
		property == "gap" || property == "row-gap" || property == "column-gap" || property == "border-radius"
}

func valueUsesToken(value string) bool {
	value = strings.TrimSpace(strings.ToLower(value))
	return strings.Contains(value, "var(") || strings.Contains(value, "env(") || strings.Contains(value, "inherit") || strings.Contains(value, "currentcolor") ||
		value == "0" || value == "none" || value == "initial" || value == "auto" || value == "transparent" || value == "canvastext" || value == "canvas"
}

var cssDimension = regexp.MustCompile(`(?i)(?:^|[\s,(])(?:\d+(?:\.\d+)?|\.\d+)(?:px|rem|em|vw|vh|vmin|vmax|ch|ex|%)(?:\b|$)`)

func hasUnboundTokenValue(value string) bool {
	if !valueUsesToken(value) {
		return true
	}
	withoutFunctions := regexp.MustCompile(`(?i)(?:var|env)\([^)]*\)`).ReplaceAllString(value, "")
	return cssDimension.MatchString(withoutFunctions)
}

func hasNamedColor(property, value string) bool {
	property = strings.ToLower(property)
	if property != "background" && property != "color" && property != "fill" && property != "stroke" &&
		!strings.Contains(property, "-color") {
		return false
	}
	if valueUsesToken(value) {
		return false
	}
	for _, keyword := range strings.Fields(strings.ToLower(value)) {
		switch strings.Trim(keyword, ",()") {
		case "transparent", "currentcolor", "canvas", "canvastext", "highlight", "highlighttext", "inherit", "initial", "unset", "none", "auto":
			return false
		}
	}
	return true
}

func cssSpecificity(selector string) (ids, classes, elements int) {
	selector = regexp.MustCompile(`\[[^]]*\]|\([^)]*\)`).ReplaceAllString(selector, " ")
	for _, match := range regexp.MustCompile(`#[\w-]+`).FindAllString(selector, -1) {
		_ = match
		ids++
	}
	for _, match := range regexp.MustCompile(`\.[\w-]+|\[[^]]*\]|:{1,2}[\w-]+`).FindAllString(selector, -1) {
		if strings.HasPrefix(match, "::") || strings.HasPrefix(match, ":where") {
			continue
		}
		classes++
	}
	selector = regexp.MustCompile(`#[\w-]+|\.[\w-]+|\[[^]]*\]|:{1,2}[\w-]+(?:\([^)]*\))?`).ReplaceAllString(selector, " ")
	for _, token := range strings.FieldsFunc(selector, func(r rune) bool {
		return r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) {
		if token != "" && token != "not" && token != "where" && token != "is" && token != "has" {
			elements++
		}
	}
	return ids, classes, elements
}

func bareElementDescendant(selector string) bool {
	parts := strings.Fields(strings.TrimSpace(selector))
	if len(parts) < 2 {
		return false
	}
	subject := strings.TrimLeft(parts[len(parts)-1], ">+~")
	if !regexp.MustCompile(`^[a-z][a-z0-9-]*$`).MatchString(subject) {
		return false
	}
	switch subject {
	case "dt", "dd", "th", "td", "pre", "input", "label":
		return false
	default:
		return true
	}
}
