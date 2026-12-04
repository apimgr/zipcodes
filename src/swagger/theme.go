package swagger

import (
	"fmt"
	"strings"

	"github.com/apimgr/zipcodes/src/common/theme"
)

// ThemePalette returns the shared site palette used by server-rendered API documentation.
func ThemePalette(mode string) theme.ThemePalette {
	if strings.EqualFold(strings.TrimSpace(mode), "light") {
		return theme.ThemePaletteLight
	}
	return theme.ThemePaletteDark
}

// ThemeCSS emits the documentation palette from the shared theme tokens.
func ThemeCSS() string {
	args := append(paletteArgs(theme.ThemePaletteDark), paletteArgs(theme.ThemePaletteLight)...)
	args = append(args, paletteArgs(theme.ThemePaletteDark)...)
	args = append(args, paletteArgs(theme.ThemePaletteLight)...)
	return fmt.Sprintf(`@layer tokens {
html.theme-dark { --swagger-background:%s; --swagger-foreground:%s; --swagger-surface:%s; --swagger-surface-alt:%s; --swagger-border:%s; --swagger-primary:%s; --swagger-success:%s; --swagger-warning:%s; --swagger-error:%s; --swagger-info:%s; }
html.theme-light { --swagger-background:%s; --swagger-foreground:%s; --swagger-surface:%s; --swagger-surface-alt:%s; --swagger-border:%s; --swagger-primary:%s; --swagger-success:%s; --swagger-warning:%s; --swagger-error:%s; --swagger-info:%s; }
html.theme-auto { color-scheme:dark; --swagger-background:%s; --swagger-foreground:%s; --swagger-surface:%s; --swagger-surface-alt:%s; --swagger-border:%s; --swagger-primary:%s; --swagger-success:%s; --swagger-warning:%s; --swagger-error:%s; --swagger-info:%s; }
}
@media (prefers-color-scheme:light) { @layer tokens { html.theme-auto { color-scheme:light; --swagger-background:%s; --swagger-foreground:%s; --swagger-surface:%s; --swagger-surface-alt:%s; --swagger-border:%s; --swagger-primary:%s; --swagger-success:%s; --swagger-warning:%s; --swagger-error:%s; --swagger-info:%s; } } }
html.theme-dark .swagger-ui, html.theme-auto .swagger-ui { background:var(--swagger-background); color:var(--swagger-foreground); }
html.theme-light .swagger-ui { background:var(--swagger-background); color:var(--swagger-foreground); }
.swagger-ui .topbar { background:var(--swagger-surface-alt); border-block-end:1px solid var(--swagger-border); }
.swagger-ui .info .title, .swagger-ui .opblock-tag { color:var(--swagger-foreground); }
.swagger-ui .opblock.opblock-get { background:color-mix(in srgb,var(--swagger-info) 10%%,transparent); border-color:var(--swagger-info); }
.swagger-ui .opblock.opblock-post { background:color-mix(in srgb,var(--swagger-success) 10%%,transparent); border-color:var(--swagger-success); }
.swagger-ui .opblock.opblock-put { background:color-mix(in srgb,var(--swagger-warning) 10%%,transparent); border-color:var(--swagger-warning); }
.swagger-ui .opblock.opblock-delete { background:color-mix(in srgb,var(--swagger-error) 10%%,transparent); border-color:var(--swagger-error); }
.swagger-ui input, .swagger-ui textarea, .swagger-ui select { background:var(--swagger-surface); color:var(--swagger-foreground); border:1px solid var(--swagger-border); }
.swagger-ui .btn { background:var(--swagger-primary); color:var(--swagger-foreground); }
`, args...)
}

func paletteArgs(palette theme.ThemePalette) []any {
	return []any{palette.Background, palette.Foreground, palette.Surface, palette.SurfaceAlt, palette.Border, palette.Primary, palette.Success, palette.Warning, palette.Error, palette.Info}
}
