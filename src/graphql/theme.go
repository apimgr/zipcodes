package graphql

import (
	"fmt"
	"strings"

	"github.com/apimgr/zipcodes/src/common/theme"
)

// ThemePalette returns the shared site palette used by the server-rendered GraphQL page.
func ThemePalette(mode string) theme.ThemePalette {
	if strings.EqualFold(strings.TrimSpace(mode), "light") {
		return theme.ThemePaletteLight
	}
	return theme.ThemePaletteDark
}

// ThemeCSS emits the GraphQL documentation palette from the shared theme tokens.
func ThemeCSS() string {
	dark, light := theme.ThemePaletteDark, theme.ThemePaletteLight
	args := append(paletteArgs(dark), paletteArgs(light)...)
	args = append(args, paletteArgs(dark)...)
	args = append(args, paletteArgs(light)...)
	return fmt.Sprintf(`@layer tokens {
html.theme-dark { --graphql-background:%s; --graphql-foreground:%s; --graphql-surface:%s; --graphql-surface-alt:%s; --graphql-border:%s; --graphql-primary:%s; --graphql-success:%s; }
html.theme-light { --graphql-background:%s; --graphql-foreground:%s; --graphql-surface:%s; --graphql-surface-alt:%s; --graphql-border:%s; --graphql-primary:%s; --graphql-success:%s; }
html.theme-auto { color-scheme:dark; --graphql-background:%s; --graphql-foreground:%s; --graphql-surface:%s; --graphql-surface-alt:%s; --graphql-border:%s; --graphql-primary:%s; --graphql-success:%s; }
}
@media (prefers-color-scheme:light) { @layer tokens { html.theme-auto { color-scheme:light; --graphql-background:%s; --graphql-foreground:%s; --graphql-surface:%s; --graphql-surface-alt:%s; --graphql-border:%s; --graphql-primary:%s; --graphql-success:%s; } } }
.graphiql-container { background:var(--graphql-background); color:var(--graphql-foreground); }
.graphiql-container .CodeMirror, .graphiql-container .result-window { background:var(--graphql-background); color:var(--graphql-foreground); }
.graphiql-container .CodeMirror-gutters { background:var(--graphql-surface-alt); border-inline-end:1px solid var(--graphql-border); }
.graphiql-container .execute-button { background:var(--graphql-success); color:var(--graphql-background); }
.graphiql-container .toolbar-button { background:var(--graphql-surface); color:var(--graphql-foreground); border:1px solid var(--graphql-border); }
`, args...)
}

func paletteArgs(palette theme.ThemePalette) []any {
	return []any{palette.Background, palette.Foreground, palette.Surface, palette.SurfaceAlt, palette.Border, palette.Primary, palette.Success}
}
