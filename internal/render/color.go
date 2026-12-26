package render

import (
	"sync"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// HeatGradientLUT holds the pre-calculated rainbow gradient
// 768 bytes, fits in L1 cache alongside other hot data
var HeatGradientLUT [256]color.RGB

func init() {
	// Pre-calculate heat gradient
	for i := range 256 {
		progress := float64(i) / 255.0
		HeatGradientLUT[i] = calculateHeatColor(progress)
	}
}

// coarseIndex holds, by lutKey, the xterm index (16-255) that looks within
// visual.CoarseBgPaletteDE of a color, or 0 where none does; the first truecolor
// buffer builds it, in about 15 ms
var coarseIndex = sync.OnceValue(func() *[consoleLUTSize]uint8 {
	var xterm [240][3]float64
	for i := range xterm {
		xterm[i] = Lab(visual.Palette256RGB(uint8(16 + i)))
	}
	t := new([consoleLUTSize]uint8)
	for key := range t {
		l, bestD := Lab(lutColor(key)), float64(visual.CoarseBgPaletteDE)
		for i := range xterm {
			if d := LabDistance(l, xterm[i]); d < bestD {
				t[key], bestD = uint8(16+i), d
			}
		}
	}
	return t
})

// coarsen rounds a cell's RGB background to the xterm color that looks like it, which
// goes out as 48;5;N, or else to the middle of its level of visual.CoarseBgStep
func coarsen(cell *terminal.Cell) {
	if i := coarseIndex()[lutKey(cell.Bg)]; i != 0 {
		cell.Bg, cell.Attrs = color.RGB{R: i}, cell.Attrs|terminal.AttrBg256
		return
	}
	cell.Bg = color.RGB{R: coarseLevel(cell.Bg.R), G: coarseLevel(cell.Bg.G), B: coarseLevel(cell.Bg.B)}
}

func coarseLevel(v uint8) uint8 {
	return v/visual.CoarseBgStep*visual.CoarseBgStep + visual.CoarseBgStep/2
}

// LerpRGB interpolates between two colors with a normalized blend factor.
func LerpRGB(a, b color.RGB, t float64) color.RGB {
	return a.Lerp(b, t)
}

// RainbowIndexColor returns a color from HeatGradientLUT mapped to index/total, an
// index outside it an end's. The range stops short of the dark extremes, for text to
// read on, and a total of one or none takes the fallback.
func RainbowIndexColor(index, total int64, fallback color.RGB) color.RGB {
	if total <= 1 {
		return fallback
	}
	lutIdx := min(max(visual.RainbowLUTMin+int((index*visual.RainbowLUTRange)/(total-1)), visual.RainbowLUTMin), visual.RainbowLUTMax)
	return HeatGradientLUT[lutIdx]
}

// calculateHeatColor returns the color for a given position in the heat meter gradient
// Progress is 0.0 to 1.0, representing position from start to end
// Only used for LUT generation
func calculateHeatColor(progress float64) color.RGB {
	if progress < 0.0 {
		progress = 0.0
	}
	if progress > 1.0 {
		progress = 1.0
	}

	// Rainbow gradient: deep red → orange → yellow → green → cyan → blue → purple/pink
	switch {
	case progress < visual.GradientSeg1: // Red to Orange
		t := progress / visual.GradientSeg1
		return color.RGB{
			R: uint8(float64(visual.GradientDeepRed.R) + (float64(visual.GradientOrange.R)-float64(visual.GradientDeepRed.R))*t),
			G: uint8(float64(visual.GradientDeepRed.G) + (float64(visual.GradientOrange.G)-float64(visual.GradientDeepRed.G))*t),
			B: uint8(float64(visual.GradientDeepRed.B) + (float64(visual.GradientOrange.B)-float64(visual.GradientDeepRed.B))*t),
		}
	case progress < visual.GradientSeg2: // Orange to Yellow
		t := (progress - visual.GradientSeg1) / (visual.GradientSeg2 - visual.GradientSeg1)
		return color.RGB{
			R: uint8(float64(visual.GradientOrange.R) + (float64(visual.GradientYellow.R)-float64(visual.GradientOrange.R))*t),
			G: uint8(float64(visual.GradientOrange.G) + (float64(visual.GradientYellow.G)-float64(visual.GradientOrange.G))*t),
			B: uint8(float64(visual.GradientOrange.B) + (float64(visual.GradientYellow.B)-float64(visual.GradientOrange.B))*t),
		}
	case progress < visual.GradientSeg3: // Yellow to Green
		t := (progress - visual.GradientSeg2) / (visual.GradientSeg3 - visual.GradientSeg2)
		return color.RGB{
			R: uint8(float64(visual.GradientYellow.R) + (float64(visual.GradientGreen.R)-float64(visual.GradientYellow.R))*t),
			G: uint8(float64(visual.GradientYellow.G) + (float64(visual.GradientGreen.G)-float64(visual.GradientYellow.G))*t),
			B: uint8(float64(visual.GradientYellow.B) + (float64(visual.GradientGreen.B)-float64(visual.GradientYellow.B))*t),
		}
	case progress < visual.GradientSeg4: // Green to Cyan
		t := (progress - visual.GradientSeg3) / (visual.GradientSeg4 - visual.GradientSeg3)
		return color.RGB{
			R: uint8(float64(visual.GradientGreen.R) + (float64(visual.GradientCyan.R)-float64(visual.GradientGreen.R))*t),
			G: uint8(float64(visual.GradientGreen.G) + (float64(visual.GradientCyan.G)-float64(visual.GradientGreen.G))*t),
			B: uint8(float64(visual.GradientGreen.B) + (float64(visual.GradientCyan.B)-float64(visual.GradientGreen.B))*t),
		}
	case progress < visual.GradientSeg5: // Cyan to Blue
		t := (progress - visual.GradientSeg4) / (visual.GradientSeg5 - visual.GradientSeg4)
		return color.RGB{
			R: uint8(float64(visual.GradientCyan.R) + (float64(visual.GradientBlue.R)-float64(visual.GradientCyan.R))*t),
			G: uint8(float64(visual.GradientCyan.G) + (float64(visual.GradientBlue.G)-float64(visual.GradientCyan.G))*t),
			B: uint8(float64(visual.GradientCyan.B) + (float64(visual.GradientBlue.B)-float64(visual.GradientCyan.B))*t),
		}
	default: // Blue to Purple/Pink
		t := (progress - visual.GradientSeg5) / (1.0 - visual.GradientSeg5)
		return color.RGB{
			R: uint8(float64(visual.GradientBlue.R) + (float64(visual.GradientPurple.R)-float64(visual.GradientBlue.R))*t),
			G: uint8(float64(visual.GradientBlue.G) + (float64(visual.GradientPurple.G)-float64(visual.GradientBlue.G))*t),
			B: uint8(float64(visual.GradientBlue.B) + (float64(visual.GradientPurple.B)-float64(visual.GradientBlue.B))*t),
		}
	}
}
