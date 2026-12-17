package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

type Mode int

const (
	ModePalette Mode = iota
	ModeBlend
	ModeEffect
	ModeDiag
)

// modes is each screen's tab, key, input and drawing, indexed by Mode
var modes = [...]struct {
	label  string
	key    terminal.Key
	handle func(terminal.Event)
	draw   func()
}{
	ModePalette: {"F1:Palette", terminal.KeyF1, handlePaletteInput, drawPaletteMode},
	ModeBlend:   {"F2:Blend", terminal.KeyF2, handleBlendInput, drawBlendMode},
	ModeEffect:  {"F3:Effect", terminal.KeyF3, handleEffectInput, drawEffectMode},
	ModeDiag:    {"F4:Analyze", terminal.KeyF4, handleDiagInput, drawDiagMode},
}

type AppState struct {
	mode      Mode
	effect    int // index into effects
	running   bool
	width     int
	height    int
	colorMode terminal.ColorMode

	// Palette mode
	paletteIdx    int
	paletteScroll int

	// Blend mode
	blendSrcIdx int
	blendDstIdx int
	blendOp     int
	blendAlpha  float64
	blendBgIdx  int

	// Effect mode - Shield
	shieldRadiusX  float64
	shieldRadiusY  float64
	shieldOpacity  float64
	shieldColorIdx int // index into shieldColors
	shieldBgIdx    int

	// Effect mode - Trail
	trailLength   int
	trailColorIdx int
	trailType     int // 0=tracer, 1=materialize

	// Effect mode - Flash
	flashFrame    int
	flashDuration int
	flashColorIdx int

	// Effect mode - Heat
	heatValue int // 0-100
	heatBgIdx int

	// Diag mode
	diagInputHex string
	diagInputRGB color.RGB

	// Hex input: the box's title, the digits typed, and what takes the color
	hexInputActive bool
	hexInputTitle  string
	hexInputBuffer string
	hexInputApply  func(color.RGB)
}

const (
	MinWidth  = 100
	MinHeight = 30
)

var (
	term  terminal.Terminal
	state AppState
	buf   *render.RenderBuffer
)

// blendOps is each operation the renderer composites with, its formula and the
// color function a cell's channels go through
var blendOps = [...]struct {
	name    string
	formula string
	blend   func(dst, src color.RGB, alpha float64) color.RGB
}{
	{"Replace", "Result = Src", func(_, src color.RGB, _ float64) color.RGB { return src }},
	{"Alpha", "Result = Dst*(1-α) + Src*α", color.Blend},
	{"Add", "Result = min(Dst + Src, 255)", color.Add},
	{"Max", "Result = max(Dst, Src)", color.Max},
	{"SoftLight", "Perez: df < 0.5 ? df-(1-2sf)*df*(1-df) : df+(2sf-1)*(G(df)-df)", color.SoftLight},
	{"Screen", "Result = 255 - (255-Dst)*(255-Src)/255", color.Screen},
	{"Overlay", "Dst<128 ? 2*Dst*Src/255 : 255-2*(255-Dst)*(255-Src)/255", color.Overlay},
}

// bgCustom is the background a hex input sets
const bgCustom = 3

var bgPresets = [...]struct {
	name  string
	color color.RGB
}{
	{"Black", color.RGB{R: 0, G: 0, B: 0}},
	{"White", color.RGB{R: 255, G: 255, B: 255}},
	{"GameBg", color.RGB{R: 26, G: 27, B: 38}},
	bgCustom: {"Custom", color.RGB{R: 128, G: 128, B: 128}},
}

func bgLabel(i int) string {
	if i == bgCustom {
		return "Custom " + bgPresets[i].color.Hex()
	}
	return bgPresets[i].name
}

func main() {
	c256 := flag.Bool("256", false, "draw in 256 colors, whatever the terminal says")
	truecolor := flag.Bool("truecolor", false, "draw in 24-bit color, whatever the terminal says")
	flag.BoolVar(truecolor, "tc", false, "short for -truecolor")
	flag.Parse()
	colorMode := terminal.DetectColorMode()
	switch {
	case flag.NArg() > 0 || *c256 && *truecolor:
		flag.Usage()
		os.Exit(2)
	case *c256:
		colorMode = terminal.ColorMode256
	case *truecolor:
		colorMode = terminal.ColorModeTrueColor
	}

	term = terminal.New(colorMode)
	if err := term.Init(); err != nil {
		fmt.Fprintf(os.Stderr, "terminal init failed: %v\n", err)
		os.Exit(1)
	}
	defer term.Fini()

	w, h := term.Size()
	state = AppState{
		mode:          ModePalette,
		running:       true,
		width:         w,
		height:        h,
		colorMode:     colorMode,
		blendAlpha:    1.0,
		shieldRadiusX: 10.0,
		shieldRadiusY: 5.0,
		shieldOpacity: 0.6,
		trailLength:   8,
		flashDuration: 10,
		heatValue:     50,
		diagInputRGB:  visual.RgbPingLineNormal,
		diagInputHex:  "996600",
	}
	buf = render.NewRenderBuffer(colorMode, w, h)

	mainLoop()
}

func mainLoop() {
	renderFrame()

	for state.running {
		ev := term.PollEvent()
		switch ev.Type {
		case terminal.EventKey:
			handleInput(ev)
		case terminal.EventResize:
			state.width = ev.Width
			state.height = ev.Height
			buf.Resize(ev.Width, ev.Height)
			term.Sync()
		case terminal.EventError:
			state.running = false
		}
		renderFrame()
	}
}

func handleInput(ev terminal.Event) {
	if state.hexInputActive {
		handleHexInput(ev)
		return
	}

	switch ev.Key {
	case terminal.KeyEscape, terminal.KeyCtrlC:
		state.running = false
		return
	case terminal.KeyTab:
		state.mode = (state.mode + 1) % Mode(len(modes))
		return
	case terminal.KeyBacktab:
		state.mode = (state.mode + Mode(len(modes)) - 1) % Mode(len(modes))
		return
	}
	for i, m := range modes {
		if ev.Key == m.key {
			state.mode = Mode(i)
			return
		}
	}
	if ev.Key == terminal.KeyRune && (ev.Rune == 'q' || ev.Rune == 'Q') {
		state.running = false
		return
	}
	modes[state.mode].handle(ev)
}

// openHexInput asks for six hex digits under title, which apply takes as a color
func openHexInput(title string, apply func(color.RGB)) {
	state.hexInputActive = true
	state.hexInputTitle = title
	state.hexInputBuffer = ""
	state.hexInputApply = apply
}

func handleHexInput(ev terminal.Event) {
	switch ev.Key {
	case terminal.KeyEscape:
		state.hexInputActive = false
	case terminal.KeyEnter:
		if len(state.hexInputBuffer) == 6 {
			state.hexInputApply(parseHex(state.hexInputBuffer))
		}
		state.hexInputActive = false
	case terminal.KeyBackspace:
		if len(state.hexInputBuffer) > 0 {
			state.hexInputBuffer = state.hexInputBuffer[:len(state.hexInputBuffer)-1]
		}
	case terminal.KeyRune:
		if len(state.hexInputBuffer) < 6 {
			r := ev.Rune
			if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
				state.hexInputBuffer += strings.ToUpper(string(r))
			}
		}
	}
}

func parseHex(s string) color.RGB {
	if len(s) != 6 {
		return color.RGB{}
	}
	r, _ := strconv.ParseUint(s[0:2], 16, 8)
	g, _ := strconv.ParseUint(s[2:4], 16, 8)
	b, _ := strconv.ParseUint(s[4:6], 16, 8)
	return color.RGB{R: uint8(r), G: uint8(g), B: uint8(b)}
}

func renderFrame() {
	buf.Clear()
	drawHeader()
	modes[state.mode].draw()
	drawFooter()
	if state.hexInputActive {
		inputBg := color.RGB{R: 40, G: 40, B: 60}
		drawBox(20, 10, 30, 5, state.hexInputTitle, color.RGB{R: 255, G: 255, B: 0}, inputBg)
		drawText(22, 12, "#"+state.hexInputBuffer+"_", color.RGB{R: 255, G: 255, B: 255}, inputBg)
		drawText(22, 13, "Enter:Apply Esc:Cancel", color.RGB{R: 100, G: 100, B: 100}, inputBg)
	}
	buf.FlushToTerminal(term)
}

func drawHeader() {
	x := 1
	for i, m := range modes {
		fg := color.RGB{R: 180, G: 180, B: 180}
		bg := color.RGB{R: 40, G: 40, B: 40}
		if Mode(i) == state.mode {
			fg = color.RGB{R: 0, G: 0, B: 0}
			bg = color.RGB{R: 0, G: 255, B: 255}
		}
		drawText(x, 0, " "+m.label+" ", fg, bg)
		x += len(m.label) + 3
	}

	modeStr := "TC"
	if state.colorMode == terminal.ColorMode256 {
		modeStr = "256"
	}
	drawText(state.width-6, 0, "["+modeStr+"]", color.RGB{R: 255, G: 255, B: 0}, color.RGB{R: 40, G: 40, B: 40})
}

func drawFooter() {
	sizeStr := fmt.Sprintf("Size: %dx%d  Min: %dx%d", state.width, state.height, MinWidth, MinHeight)
	drawText(state.width-len(sizeStr)-1, state.height-1, sizeStr, color.RGB{R: 100, G: 100, B: 100}, color.RGB{R: 0, G: 0, B: 0})
	drawText(1, state.height-1, "Q:Quit Tab/Shift-Tab:Mode", color.RGB{R: 100, G: 100, B: 100}, color.RGB{R: 0, G: 0, B: 0})
}
