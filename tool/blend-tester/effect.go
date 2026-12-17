package main

import (
	"fmt"
	"math"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// effects is each effect's tab, input and drawing, picked by its tab's digit
var effects = [...]struct {
	label  string
	handle func(terminal.Event)
	draw   func(startY int, fg, bg color.RGB)
}{
	{"1:Shield", handleShieldInput, drawShieldEffect},
	{"2:Trail", handleTrailInput, drawTrailEffect},
	{"3:Flash", handleFlashInput, drawFlashEffect},
	{"4:Heat", handleHeatInput, drawHeatEffect},
}

// shieldCustom is the shield color a hex input sets
const shieldCustom = 3

// shieldColors is what C cycles the shield through
var shieldColors = [...]struct {
	name  string
	color color.RGB
}{
	{"Gray (No Char)", color.RGB{R: 128, G: 128, B: 128}},
	{"Blue (Dark/Normal/Bright)", visual.RgbGlyphBlueNormal},
	{"Green (Dark/Normal/Bright)", visual.RgbGlyphGreenNormal},
	shieldCustom: {"Custom", color.RGB{}},
}

func handleEffectInput(ev terminal.Event) {
	if i := int(ev.Rune - '1'); ev.Key == terminal.KeyRune && i >= 0 && i < len(effects) {
		state.effect = i
	}
	effects[state.effect].handle(ev)
}

func handleShieldInput(ev terminal.Event) {
	switch ev.Key {
	case terminal.KeyUp:
		if state.shieldRadiusY < 10.0 {
			state.shieldRadiusY += 0.5
		}
	case terminal.KeyDown:
		if state.shieldRadiusY > 1.0 {
			state.shieldRadiusY -= 0.5
		}
	case terminal.KeyLeft:
		if state.shieldRadiusX > 1.0 {
			state.shieldRadiusX -= 0.5
		}
	case terminal.KeyRight:
		if state.shieldRadiusX < 15.0 {
			state.shieldRadiusX += 0.5
		}
	case terminal.KeyRune:
		switch ev.Rune {
		case 'o', 'O':
			state.shieldOpacity -= 0.05
			if state.shieldOpacity < 0.1 {
				state.shieldOpacity = 0.1
			}
		case 'p', 'P':
			state.shieldOpacity += 0.05
			if state.shieldOpacity > 1.0 {
				state.shieldOpacity = 1.0
			}
		case 'c', 'C':
			state.shieldColorIdx = (state.shieldColorIdx + 1) % len(shieldColors)
		case 'b', 'B':
			state.shieldBgIdx = (state.shieldBgIdx + 1) % len(bgPresets)
		case 'h', 'H':
			openHexInput(" Shield Color ", func(c color.RGB) {
				shieldColors[shieldCustom].color = c
				state.shieldColorIdx = shieldCustom
			})
		}
	}
}

func handleTrailInput(ev terminal.Event) {
	switch ev.Key {
	case terminal.KeyUp:
		if state.trailLength < 20 {
			state.trailLength++
		}
	case terminal.KeyDown:
		if state.trailLength > 1 {
			state.trailLength--
		}
	case terminal.KeyRune:
		switch ev.Rune {
		case 'c', 'C':
			state.trailColorIdx = (state.trailColorIdx + 1) % len(gamePalette)
		case 't', 'T':
			state.trailType = (state.trailType + 1) % 2
		}
	}
}

func handleFlashInput(ev terminal.Event) {
	switch ev.Key {
	case terminal.KeyUp:
		if state.flashFrame < state.flashDuration-1 {
			state.flashFrame++
		}
	case terminal.KeyDown:
		if state.flashFrame > 0 {
			state.flashFrame--
		}
	case terminal.KeyLeft:
		if state.flashDuration > 1 {
			state.flashDuration--
			if state.flashFrame >= state.flashDuration {
				state.flashFrame = state.flashDuration - 1
			}
		}
	case terminal.KeyRight:
		if state.flashDuration < 30 {
			state.flashDuration++
		}
	case terminal.KeyRune:
		switch ev.Rune {
		case 'c', 'C':
			state.flashColorIdx = (state.flashColorIdx + 1) % len(gamePalette)
		}
	}
}

func handleHeatInput(ev terminal.Event) {
	switch ev.Key {
	case terminal.KeyUp, terminal.KeyRight:
		if state.heatValue < 100 {
			state.heatValue += 5
		}
	case terminal.KeyDown, terminal.KeyLeft:
		if state.heatValue > 0 {
			state.heatValue -= 5
		}
	case terminal.KeyRune:
		switch ev.Rune {
		case 'b', 'B':
			state.heatBgIdx = (state.heatBgIdx + 1) % len(bgPresets)
		}
	}
}

func drawEffectMode() {
	startY := 2
	fg := color.RGB{R: 180, G: 180, B: 180}
	bg := color.RGB{R: 20, G: 20, B: 30}

	x := 1
	for i, e := range effects {
		tabFg := color.RGB{R: 150, G: 150, B: 150}
		tabBg := color.RGB{R: 40, G: 40, B: 40}
		if i == state.effect {
			tabFg = color.RGB{R: 0, G: 0, B: 0}
			tabBg = color.RGB{R: 0, G: 200, B: 200}
		}
		drawText(x, startY, " "+e.label+" ", tabFg, tabBg)
		x += len(e.label) + 3
	}
	effects[state.effect].draw(startY+2, fg, bg)
}

func drawShieldEffect(startY int, fg, bg color.RGB) {
	drawText(1, startY, "←→:RadX ↑↓:RadY O/P:Opacity C:Color B:Bg H:HexColor", color.RGB{R: 100, G: 100, B: 100}, bg)
	startY += 2

	shieldColor := shieldColors[state.shieldColorIdx].color
	colorLabel := shieldColors[state.shieldColorIdx].name
	if state.shieldColorIdx == shieldCustom {
		colorLabel += " " + shieldColor.Hex()
	}
	drawText(1, startY, fmt.Sprintf("RadiusX: %.1f  RadiusY: %.1f  Opacity: %.2f", state.shieldRadiusX, state.shieldRadiusY, state.shieldOpacity), fg, bg)
	startY++
	drawText(1, startY, "Color: "+colorLabel, fg, bg)
	drawSwatch(8+len(colorLabel), startY, 4, shieldColor)
	startY++

	bgColor := bgPresets[state.shieldBgIdx].color
	drawText(1, startY, "Background: "+bgLabel(state.shieldBgIdx), fg, bg)
	startY += 2

	previewW := int(state.shieldRadiusX)*2 + 3
	previewH := int(state.shieldRadiusY)*2 + 3
	if previewW > 40 {
		previewW = 40
	}
	if previewH > 15 {
		previewH = 15
	}

	centerX := previewW / 2
	centerY := previewH / 2

	tcStartX := 2
	drawText(tcStartX, startY, "TrueColor:", fg, bg)
	startY++
	drawShieldPreview(tcStartX, startY, previewW, previewH, centerX, centerY, shieldColor, bgColor, true)

	x256StartX := tcStartX + previewW + 5
	drawText(x256StartX, startY-1, "256-Color:", fg, bg)
	drawShieldPreview(x256StartX, startY, previewW, previewH, centerX, centerY, shieldColor, bgColor, false)

	startY += previewH + 2
	drawBox(0, startY, 70, 5, " Shield Blend (Screen) ", color.RGB{R: 80, G: 80, B: 80}, bg)
	drawText(2, startY+1, "falloff = (1 - dist)²", color.RGB{R: 200, G: 200, B: 100}, bg)
	drawText(2, startY+2, "alpha = falloff × maxOpacity", color.RGB{R: 200, G: 200, B: 100}, bg)
	drawText(2, startY+3, "Screen: 255 - (255-Dst)*(255-Src)/255", color.RGB{R: 200, G: 200, B: 100}, bg)
}

func drawShieldPreview(startX, startY, w, h, cx, cy int, shieldColor, bgColor color.RGB, trueColor bool) {
	invRxSq := 1.0 / (state.shieldRadiusX * state.shieldRadiusX)
	invRySq := 1.0 / (state.shieldRadiusY * state.shieldRadiusY)

	for y := range h {
		for x := range w {
			screenX := startX + x
			screenY := startY + y

			dx := float64(x - cx)
			dy := float64(y - cy)

			normalizedDistSq := dx*dx*invRxSq + dy*dy*invRySq

			if normalizedDistSq > 1.0 {
				buf.SetWithBg(screenX, screenY, '·', color.RGB{R: 60, G: 60, B: 60}, bgColor)
				continue
			}

			dist := math.Sqrt(normalizedDistSq)

			if x == cx && y == cy {
				buf.SetWithBg(screenX, screenY, '+', color.RGB{R: 255, G: 255, B: 255}, bgColor)
				continue
			}

			if trueColor {
				falloff := (1.0 - dist) * (1.0 - dist)
				alpha := falloff * state.shieldOpacity
				blended := color.Screen(bgColor, shieldColor, alpha)
				buf.SetWithBg(screenX, screenY, ' ', blended, blended)
			} else {
				// 256 colors: the rim alone, as the shield renderer's paint256 draws it
				if dist < 0.6 {
					buf.SetWithBg(screenX, screenY, ' ', bgColor, bgColor)
				} else {
					blended := color.Screen(bgColor, shieldColor, 0.6)
					rgb256 := visual.Palette256RGB(color.RGBTo256(blended))
					buf.SetWithBg(screenX, screenY, ' ', rgb256, rgb256)
				}
			}
		}
	}
}

func drawTrailEffect(startY int, fg, bg color.RGB) {
	drawText(1, startY, "↑↓:Length C:Color T:Type(Tracer/Materialize)", color.RGB{R: 100, G: 100, B: 100}, bg)
	startY += 2

	typeName := "Tracer"
	baseColor := visual.RgbTracerPositive
	if state.trailType == 1 {
		typeName = "Materialize"
		baseColor = visual.RgbMaterialize
	}
	if state.trailColorIdx > 0 && state.trailColorIdx < len(gamePalette) {
		baseColor = gamePalette[state.trailColorIdx].Color
	}

	drawText(1, startY, fmt.Sprintf("Type: %s  Length: %d  BaseColor:", typeName, state.trailLength), fg, bg)
	drawSwatch(45, startY, 4, baseColor)
	startY += 2

	drawText(1, startY, "Gradient (head→tail):", fg, bg)
	startY++

	drawText(1, startY, "TC:", fg, bg)
	for i := range state.trailLength {
		opacity := 1.0 - (float64(i) / float64(state.trailLength))
		if opacity < 0 {
			opacity = 0
		}
		scaled := color.Scale(baseColor, opacity)
		buf.SetWithBg(5+i*2, startY, '█', scaled, bg)
		buf.SetWithBg(6+i*2, startY, '█', scaled, bg)
	}
	startY++

	drawText(1, startY, "256:", fg, bg)
	for i := range state.trailLength {
		opacity := 1.0 - (float64(i) / float64(state.trailLength))
		if opacity < 0 {
			opacity = 0
		}
		scaled := color.Scale(baseColor, opacity)
		rgb256 := visual.Palette256RGB(color.RGBTo256(scaled))
		buf.SetWithBg(5+i*2, startY, '█', rgb256, bg)
		buf.SetWithBg(6+i*2, startY, '█', rgb256, bg)
	}
	startY += 2

	drawBox(0, startY, 50, 3, " Trail Formula ", color.RGB{R: 80, G: 80, B: 80}, bg)
	drawText(2, startY+1, "opacity = 1.0 - (idx / length)", color.RGB{R: 200, G: 200, B: 100}, bg)
}

func drawFlashEffect(startY int, fg, bg color.RGB) {
	drawText(1, startY, "↑↓:Frame ←→:Duration C:Color", color.RGB{R: 100, G: 100, B: 100}, bg)
	startY += 2

	baseColor := visual.RgbRemovalFlash
	if state.flashColorIdx > 0 && state.flashColorIdx < len(gamePalette) {
		baseColor = gamePalette[state.flashColorIdx].Color
	}

	drawText(1, startY, fmt.Sprintf("Frame: %d/%d  BaseColor:", state.flashFrame+1, state.flashDuration), fg, bg)
	drawSwatch(30, startY, 4, baseColor)
	startY += 2

	opacity := 1.0 - (float64(state.flashFrame) / float64(state.flashDuration))
	if opacity < 0 {
		opacity = 0
	}

	// A flash adds to the foreground
	flashColor := color.RGB{
		R: uint8(float64(baseColor.R) * opacity),
		G: uint8(float64(baseColor.G) * opacity),
		B: uint8(float64(baseColor.B) * opacity),
	}

	drawText(1, startY, fmt.Sprintf("Opacity: %.2f", opacity), fg, bg)
	startY++
	drawText(1, startY, "Flash contribution:", fg, bg)
	drawSwatch(22, startY, 6, flashColor)
	drawText(29, startY, fmt.Sprintf("(%3d,%3d,%3d)", flashColor.R, flashColor.G, flashColor.B), color.RGB{R: 150, G: 150, B: 150}, bg)
	startY += 2

	drawText(1, startY, "Add blend on char 'A' (green):", fg, bg)
	startY++
	charFg := visual.RgbGlyphGreenNormal
	addedTC := color.Add(charFg, flashColor, 1.0)
	idx := color.RGBTo256(addedTC)
	added256 := visual.Palette256RGB(idx)

	drawText(1, startY, "TC:", fg, bg)
	buf.SetWithBg(5, startY, 'A', addedTC, bg)
	drawText(7, startY, fmt.Sprintf("(%3d,%3d,%3d)", addedTC.R, addedTC.G, addedTC.B), color.RGB{R: 150, G: 150, B: 150}, bg)

	drawText(30, startY, "256:", fg, bg)
	buf.SetWithBg(35, startY, 'A', added256, bg)
	drawText(37, startY, fmt.Sprintf("idx=%3d", idx), color.RGB{R: 150, G: 150, B: 150}, bg)
	startY += 2

	drawBox(0, startY, 55, 4, " Flash Formula (BlendAddFg) ", color.RGB{R: 80, G: 80, B: 80}, bg)
	drawText(2, startY+1, "opacity = 1.0 - (elapsed / duration)", color.RGB{R: 200, G: 200, B: 100}, bg)
	drawText(2, startY+2, "result = min(charFg + flashColor*opacity, 255)", color.RGB{R: 200, G: 200, B: 100}, bg)
}

func drawHeatEffect(startY int, fg, bg color.RGB) {
	drawText(1, startY, "←→ ↑↓:Value B:Background", color.RGB{R: 100, G: 100, B: 100}, bg)
	startY += 2

	bgColor := bgPresets[state.heatBgIdx].color
	drawText(1, startY, fmt.Sprintf("Heat Value: %d%%  Background: %s", state.heatValue, bgLabel(state.heatBgIdx)), fg, bg)
	startY += 2

	drawText(1, startY, "Heat Meter Gradient (0→100%):", fg, bg)
	startY++

	gradientW := 60
	drawText(1, startY, "TC:", fg, bgColor)
	for i := range gradientW {
		progress := float64(i+1) / float64(gradientW)
		c := getHeatColor(progress)
		buf.SetWithBg(5+i, startY, ' ', c, c)
	}
	startY++

	drawText(1, startY, "256:", fg, bgColor)
	for i := range gradientW {
		progress := float64(i+1) / float64(gradientW)
		rgb256 := visual.Palette256RGB(color.RGBTo256(getHeatColor(progress)))
		buf.SetWithBg(5+i, startY, ' ', rgb256, rgb256)
	}
	startY += 2

	progress := float64(state.heatValue) / 100.0
	currentColor := getHeatColor(progress)
	drawText(1, startY, fmt.Sprintf("Current (%d%%):", state.heatValue), fg, bgColor)
	drawSwatch(18, startY, 6, currentColor)

	info := AnalyzeColor(currentColor)
	drawText(25, startY, fmt.Sprintf("TC: (%3d,%3d,%3d)", currentColor.R, currentColor.G, currentColor.B), color.RGB{R: 150, G: 150, B: 150}, bgColor)
	startY++
	drawText(25, startY, fmt.Sprintf("256: idx=%3d → (%3d,%3d,%3d)", info.Redmean256, info.Redmean256Bg.R, info.Redmean256Bg.G, info.Redmean256Bg.B), color.RGB{R: 150, G: 150, B: 150}, bgColor)
	startY += 2

	drawText(1, startY, "Segments: 0  10  20  30  40  50  60  70  80  90 100", color.RGB{R: 120, G: 120, B: 120}, bgColor)
}

func getHeatColor(progress float64) color.RGB {
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	idx := int(progress * 255)
	return render.HeatGradientLUT[idx]
}
