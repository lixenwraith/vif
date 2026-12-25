package game

import (
	"sync/atomic"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/terminal/android"
	"github.com/lixenwraith/terminal/atlas"
	"github.com/lixenwraith/terminal/glyph"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// eventQueue holds what the app posts while the run's loop is busy; a post never
// waits, since the poster is Android's UI thread
const eventQueue = 256

// view is the activity's SurfaceView as an app.Presentation: an android.View,
// which holds the grid, the frames the drawer takes and the touches and keys as
// terminal events, with what is the game's. The app draws the menu itself: each
// snapshot goes to the listener, and its ops come back on a channel.
type view struct {
	*android.View
	listener Listener
	away     chan bool
	menuOps  chan mode.MenuOp
	held     atomic.Bool // the drawer was handed the texture this run opened on
}

// newView opens the view at cell, a zoom vif.toml kept, 0 for none
func newView(raster bool, density float32, cell float64) *view {
	return &view{
		View: android.NewView(android.Config{Font: atlas.Hack(), Raster: raster, Density: density, Cell: cell,
			Zoom:    glyph.Zoom{Least: parameter.CellLeast, Most: parameter.CellMost, Step: parameter.CellStep},
			BarRows: parameter.StatusRows}),
		away: make(chan bool, eventQueue), menuOps: make(chan mode.MenuOp, eventQueue)}
}

func (v *view) Name() string           { return "android" }
func (v *view) Dependencies() []string { return nil }
func (v *view) Init() error            { return nil }
func (v *view) Start() error           { return nil }
func (v *view) Stop() error            { return nil }

func (v *view) Surface() render.Surface     { return v }
func (v *view) Away() <-chan bool           { return v.away }
func (v *view) MenuOps() <-chan mode.MenuOp { return v.menuOps }

// Menu hands the app the menu to draw, as gomobile passes a tree: JSON in a string,
// empty for a closed menu
func (v *view) Menu(snapshot []byte) { v.listener.Menu(string(snapshot)) }

func (v *view) CellAspect() vmath.Aspect { return vmath.Aspect(v.Aspect()) }

// AtlasChanged hands over the texture the run opened on first, whichever strike it
// is: the app built its drawer from Atlas before a run had sized a cell
func (v *view) AtlasChanged() []byte {
	if v.held.CompareAndSwap(false, true) {
		return v.Atlas()
	}
	return v.View.AtlasChanged()
}

func (v *view) setAway(away bool) {
	select {
	case v.away <- away:
	default:
	}
}

// Probe is a run of frames as a view hands its drawer them, with glyph.Raster's pixels for each:
// the oracle the instrumented test checks a Java drawer against, same frame, same pixels
type Probe struct {
	view   *android.View
	strike *glyph.Atlas
	cols   int
	cells  []terminal.Cell   // the last frame
	next   [][]terminal.Cell // those to come
}

// The cluster a faced probe has in its cells
const probeCluster, probeRunes = terminal.ClusterFirst, "e\u0301"

// NewProbe lays the probe out cols cells wide in the strike height pixels tall: glyph.NewProbe's
// frame over the shipped font, which brings no slot, or where faced two of what a face draws, a
// glyph of one column, one of a pair and a cluster, then one more that moves those along
func NewProbe(cols, height int32, faced bool) *Probe {
	font := atlas.Hack()
	if faced {
		font = facedFont()
	}
	p := &Probe{strike: font.Strike(int(height)), cols: int(cols)}
	p.view = android.NewView(android.Config{Font: font, Density: 1, Cell: float64(height)})
	if !faced {
		cells, _, _ := glyph.NewProbe(glyph.NewTexture(p.strike), p.cols).Cells()
		p.next = [][]terminal.Cell{cells}
		return p
	}
	p.view.SetCluster(probeCluster, probeRunes)
	line := []terminal.Cell{{Rune: 'x', Attrs: terminal.AttrUnderline}, {Rune: '一', Attrs: terminal.AttrWide},
		{Attrs: terminal.AttrSpacer}, {Rune: probeCluster, Attrs: terminal.AttrStrikethrough}}
	cells := []terminal.Cell{{Rune: 'Q'}}
	for i := range p.cols {
		cells = append(cells, line[i%len(line)])
	}
	for i := range cells {
		// Channels all or nothing: in any other a Canvas may round a pixel covered in part a
		// level or two off the raster's
		c := &cells[i]
		c.Fg.R, c.Fg.G, c.Bg.R = 255, 255, 255
	}
	p.next = [][]terminal.Cell{cells[1:], cells[:p.cols]}
	return p
}

// facedFont has the shipped font's cell sizes and no glyph of its own: a face draws them all
func facedFont() *glyph.Font {
	strikes := atlas.Hack().Strikes()
	file := append([]byte("TGF1"), byte(len(strikes)), 0, 0, 0, 0, 0, 0, 0) // no name, no runes
	for _, s := range strikes {
		file = append(file, byte(s.Width), 0, byte(s.Height), 0)
	}
	font, err := glyph.Parse(file)
	if err != nil {
		panic("probe: " + err.Error())
	}
	font.Fallback = []glyph.Face{probeFace{}}
	return font
}

// probeFace draws any runes, in every share of a pixel there is
type probeFace struct{}

func (probeFace) Cover(mask []byte, runes []rune, _, _, _ int) bool {
	for i := range mask {
		mask[i] = byte(i * 37)
		for _, r := range runes {
			mask[i] += byte(r)
		}
	}
	return true
}

// Atlas is the texture as a drawer made now is handed it, with the slots of the frames so far:
// the next frame is whole
func (p *Probe) Atlas() []byte {
	p.view.Sync()
	return p.view.Atlas()
}

// Frame is the next frame as the drawer takes it, nil past the last until Atlas has it again
func (p *Probe) Frame() []byte {
	if len(p.next) > 0 {
		p.cells, p.next = p.next[0], p.next[1:]
	}
	p.view.Flush(p.cells, p.cols, len(p.cells)/p.cols)
	return p.view.Take()
}

// Pixels is the last frame as glyph.Raster draws it, RGBA rows top first
func (p *Probe) Pixels() []byte {
	r := glyph.NewRaster(p.strike)
	r.SetCluster(probeCluster, probeRunes)
	r.Flush(p.cells, p.cols, len(p.cells)/p.cols)
	return r.Pix()
}
