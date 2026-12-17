package main

import (
	"fmt"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// cubeMidpoints are where a channel steps to the next cube level, for the naive
// mapping that Redmean is set against
var cubeMidpoints = [6]int{0, 47, 115, 155, 195, 235}

// NaiveCube256 snaps each channel to its nearest cube level, or a gray to the ramp,
// with no Redmean weighting
func NaiveCube256(c color.RGB) uint8 {
	if c.R == c.G && c.G == c.B {
		if c.R < 8 {
			return 16
		}
		if c.R > 238 {
			return 231
		}
		return color.Gray256((c.R - 8) / 10)
	}
	return color.Cube256(uint8(snapToCube(int(c.R))), uint8(snapToCube(int(c.G))), uint8(snapToCube(int(c.B))))
}

// cubeLevel is the channel value of cube level i
func cubeLevel(i int) uint8 { return visual.Palette256RGB(color.Cube256(uint8(i), 0, 0)).R }

func snapToCube(v int) int {
	for i := range 5 {
		if v < cubeMidpoints[i+1] {
			return i
		}
	}
	return 5
}

type ColorInfo struct {
	RGB          color.RGB
	Hex          string
	Redmean256   uint8
	Redmean256Bg color.RGB
	Naive256     uint8
	Naive256RGB  color.RGB
	DeltaR       int
	DeltaG       int
	DeltaB       int
}

func AnalyzeColor(c color.RGB) ColorInfo {
	redmeanIdx := color.RGBTo256(c)
	naiveIdx := NaiveCube256(c)
	redmeanRGB := visual.Palette256RGB(redmeanIdx)
	naiveRGB := visual.Palette256RGB(naiveIdx)

	return ColorInfo{
		RGB:          c,
		Hex:          fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B),
		Redmean256:   redmeanIdx,
		Redmean256Bg: redmeanRGB,
		Naive256:     naiveIdx,
		Naive256RGB:  naiveRGB,
		DeltaR:       int(c.R) - int(redmeanRGB.R),
		DeltaG:       int(c.G) - int(redmeanRGB.G),
		DeltaB:       int(c.B) - int(redmeanRGB.B),
	}
}

func drawText(x, y int, text string, fg, bg color.RGB) {
	for i, ch := range text {
		if x+i >= 0 && x+i < state.width && y >= 0 && y < state.height {
			buf.SetWithBg(x+i, y, ch, fg, bg)
		}
	}
}

func drawSwatch(x, y, w int, c color.RGB) {
	for i := range w {
		if x+i >= 0 && x+i < state.width && y >= 0 && y < state.height {
			buf.SetWithBg(x+i, y, ' ', c, c)
		}
	}
}

func drawSwatchChar(x, y int, ch rune, fg, bg color.RGB) {
	if x >= 0 && x < state.width && y >= 0 && y < state.height {
		buf.SetWithBg(x, y, ch, fg, bg)
	}
}

func drawBox(x, y, w, h int, title string, fg, bg color.RGB) {
	drawSwatchChar(x, y, '┌', fg, bg)
	for i := 1; i < w-1; i++ {
		drawSwatchChar(x+i, y, '─', fg, bg)
	}
	drawSwatchChar(x+w-1, y, '┐', fg, bg)

	if title != "" && len(title)+2 < w-2 {
		tx := x + (w-len(title))/2
		drawText(tx, y, title, color.RGB{R: 255, G: 255, B: 0}, bg)
	}

	for j := 1; j < h-1; j++ {
		drawSwatchChar(x, y+j, '│', fg, bg)
		for i := 1; i < w-1; i++ {
			drawSwatchChar(x+i, y+j, ' ', fg, bg)
		}
		drawSwatchChar(x+w-1, y+j, '│', fg, bg)
	}

	drawSwatchChar(x, y+h-1, '└', fg, bg)
	for i := 1; i < w-1; i++ {
		drawSwatchChar(x+i, y+h-1, '─', fg, bg)
	}
	drawSwatchChar(x+w-1, y+h-1, '┘', fg, bg)
}

func drawColorInfo(x, y int, info ColorInfo) int {
	fg := color.RGB{R: 200, G: 200, B: 200}
	bg := color.RGB{R: 20, G: 20, B: 30}

	line := y
	drawText(x, line, fmt.Sprintf("RGB: (%3d,%3d,%3d)  Hex: %s", info.RGB.R, info.RGB.G, info.RGB.B, info.Hex), fg, bg)
	drawSwatch(x+38, line, 3, info.RGB)
	line++

	drawText(x, line, fmt.Sprintf("Redmean 256: idx=%3d → (%3d,%3d,%3d)", info.Redmean256, info.Redmean256Bg.R, info.Redmean256Bg.G, info.Redmean256Bg.B), fg, bg)
	drawSwatch(x+38, line, 3, info.Redmean256Bg)
	line++

	drawText(x, line, fmt.Sprintf("Naive 256:   idx=%3d → (%3d,%3d,%3d)", info.Naive256, info.Naive256RGB.R, info.Naive256RGB.G, info.Naive256RGB.B), fg, bg)
	drawSwatch(x+38, line, 3, info.Naive256RGB)
	line++

	drawText(x, line, fmt.Sprintf("Delta (Redmean): R%+4d G%+4d B%+4d", info.DeltaR, info.DeltaG, info.DeltaB), color.RGB{R: 150, G: 150, B: 150}, bg)
	line++

	return line
}
