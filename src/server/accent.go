package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

var accentBackgrounds = [][3]uint8{{40, 42, 54}, {255, 255, 255}}

func runtimeAccentCSS(accent string) string {
	dark, light, ok := accessibleAccentColors(accent)
	if !ok {
		return ""
	}
	darkTint := fmt.Sprintf("rgb(%d %d %d / 0.15)", dark[0], dark[1], dark[2])
	lightTint := fmt.Sprintf("rgb(%d %d %d / 0.12)", light[0], light[1], light[2])
	return fmt.Sprintf(`:root, html.theme-auto {
  --color-primary: %s;
  --color-primary-bg: %s;
}
html.theme-light {
  --color-primary: %s;
  --color-primary-bg: %s;
}
@media (prefers-color-scheme: light) {
  html.theme-auto {
    --color-primary: %s;
    --color-primary-bg: %s;
  }
}
`, hexAccent(dark), darkTint, hexAccent(light), lightTint, hexAccent(light), lightTint)
}

func accessibleAccentColors(accent string) ([3]uint8, [3]uint8, bool) {
	base, ok := parseHexAccent(accent)
	if !ok {
		return [3]uint8{}, [3]uint8{}, false
	}
	hue, saturation, lightness := rgbToHSL(base)
	dark := adjustAccentContrast(base, hue, saturation, lightness, accentBackgrounds[0], 1)
	light := adjustAccentContrast(base, hue, saturation, lightness, accentBackgrounds[1], -1)
	return dark, light, true
}

func parseHexAccent(value string) ([3]uint8, bool) {
	var color [3]uint8
	if len(value) != 7 || value[0] != '#' {
		return color, false
	}
	for index := range color {
		channel, err := strconv.ParseUint(value[1+index*2:3+index*2], 16, 8)
		if err != nil {
			return [3]uint8{}, false
		}
		color[index] = uint8(channel)
	}
	return color, true
}

func adjustAccentContrast(base [3]uint8, hue, saturation, lightness float64, background [3]uint8, direction float64) [3]uint8 {
	if contrastRatio(base, background) >= 4.5 {
		return base
	}
	for step := 1; step <= 100; step++ {
		candidateLightness := math.Max(0, math.Min(1, lightness+direction*float64(step)/100))
		candidate := hslToRGB(hue, saturation, candidateLightness)
		if contrastRatio(candidate, background) >= 4.5 {
			return candidate
		}
		if candidateLightness == 0 || candidateLightness == 1 {
			break
		}
	}
	return base
}

func contrastRatio(left, right [3]uint8) float64 {
	leftLuminance := relativeLuminance(left)
	rightLuminance := relativeLuminance(right)
	if leftLuminance < rightLuminance {
		leftLuminance, rightLuminance = rightLuminance, leftLuminance
	}
	return (leftLuminance + 0.05) / (rightLuminance + 0.05)
}

func relativeLuminance(color [3]uint8) float64 {
	components := [3]float64{linearColor(color[0]), linearColor(color[1]), linearColor(color[2])}
	return 0.2126*components[0] + 0.7152*components[1] + 0.0722*components[2]
}

func linearColor(channel uint8) float64 {
	value := float64(channel) / 255
	if value <= 0.04045 {
		return value / 12.92
	}
	return math.Pow((value+0.055)/1.055, 2.4)
}

func rgbToHSL(color [3]uint8) (float64, float64, float64) {
	red, green, blue := float64(color[0])/255, float64(color[1])/255, float64(color[2])/255
	maximum := math.Max(red, math.Max(green, blue))
	minimum := math.Min(red, math.Min(green, blue))
	delta := maximum - minimum
	lightness := (maximum + minimum) / 2
	if delta == 0 {
		return 0, 0, lightness
	}
	saturation := delta / (1 - math.Abs(2*lightness-1))
	var hue float64
	switch maximum {
	case red:
		hue = math.Mod((green-blue)/delta, 6)
	case green:
		hue = (blue-red)/delta + 2
	default:
		hue = (red-green)/delta + 4
	}
	hue *= 60
	if hue < 0 {
		hue += 360
	}
	return hue, saturation, lightness
}

func hslToRGB(hue, saturation, lightness float64) [3]uint8 {
	chroma := (1 - math.Abs(2*lightness-1)) * saturation
	x := chroma * (1 - math.Abs(math.Mod(hue/60, 2)-1))
	match := lightness - chroma/2
	var red, green, blue float64
	switch {
	case hue < 60:
		red, green = chroma, x
	case hue < 120:
		red, green = x, chroma
	case hue < 180:
		green, blue = chroma, x
	case hue < 240:
		green, blue = x, chroma
	case hue < 300:
		red, blue = x, chroma
	default:
		red, blue = chroma, x
	}
	return [3]uint8{
		uint8(math.Round((red + match) * 255)),
		uint8(math.Round((green + match) * 255)),
		uint8(math.Round((blue + match) * 255)),
	}
}

func hexAccent(color [3]uint8) string {
	return "#" + strings.ToUpper(fmt.Sprintf("%02x%02x%02x", color[0], color[1], color[2]))
}
