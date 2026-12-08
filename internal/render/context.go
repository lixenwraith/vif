package render

import (
	"math"
	"time"
	"unicode/utf8"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// RenderContext provides frame state for renderers, passed by value
type RenderContext struct {
	// Time state
	GameTime  time.Time
	DeltaTime float64
	IsPaused  bool

	// The cell of the cursor this run looks from, its own or the one a viewer
	// follows (PlayerResource.Viewed); CursorValid is false when it has none
	CursorX     int
	CursorY     int
	CursorValid bool

	// Screen margins (game area offset from terminal origin)
	GameXOffset int
	GameYOffset int

	// Viewport dimensions (visible game area, terminal-derived)
	ViewportWidth  int
	ViewportHeight int

	// Camera position (top-left of viewport in map coordinates)
	// When map <= viewport: 0
	// When map > viewport: [0, MapDim - ViewportDim]
	CameraX int
	CameraY int

	// Map centering offset (viewport coordinates)
	// Non-zero when map dimension < viewport dimension
	MapOffsetX int
	MapOffsetY int

	// Map dimensions (simulation bounds) and the cell aspect the geometry runs at
	MapWidth   int
	MapHeight  int
	CellAspect vmath.Aspect

	// Screen dimensions (terminal size)
	ScreenWidth  int
	ScreenHeight int

	// StatusCovered: a keyboard covers the status bar and the host shows the left
	// half of its bottom row again above it, so the bar keeps its input to that half
	StatusCovered bool

	// Prompt is the status line shown while no message is: what a game waiting for
	// its start asks of the player, over the scenario's goal till then
	Prompt string

	// StartScreen: the launch waits behind the start screen for its press, and the
	// screen's button asks for it in Prompt's place on the status line. StartHelp is
	// the label of its button that opens help, which a held game has and a join's
	// wait has not.
	StartScreen bool
	StartHelp   string

	// StartIdentity: the start screen is a join's and its game keeps a place for
	// this run, so the button that asks to reset its identity stands under the
	// prompt; StartAsk: the window that button opens is up.
	StartIdentity bool
	StartAsk      bool

	// StartSteps are the launch's steps still running, a row each under the start
	// screen's button. StartBoot: the screen is the launch's while its run is built,
	// laid out as the run's will be but without the button, which no press reaches yet.
	StartSteps []StartStep
	StartBoot  bool

	// NativeMenu: the host draws the configuration menu with its own widgets, so the
	// overlay leaves the menu layout undrawn
	NativeMenu bool

	// WindowOpen: the menu or another window is up over the game. OcclusionDim,
	// DimPause and DimMenu are the player's display switches (GameContext's).
	WindowOpen                      bool
	OcclusionDim, DimPause, DimMenu bool
}

// NewRenderContextFromGame creates a RenderContext from engine.GameContext and TimeResource
func NewRenderContextFromGame(ctx *engine.GameContext, timeRes engine.TimeResource, cursorX, cursorY int, cursorValid bool) RenderContext {
	config := ctx.World.Resources.Config

	// Map centering offset when map < viewport; shared with the mouse transform,
	// which is its inverse
	mapOffsetX, mapOffsetY := config.MapOffset()

	return RenderContext{
		GameTime:  timeRes.GameTime,
		DeltaTime: timeRes.DeltaTime.Seconds(),
		IsPaused:  ctx.TimeCtl.IsPaused(),

		CursorX:     cursorX,
		CursorY:     cursorY,
		CursorValid: cursorValid,

		GameXOffset: ctx.GameXOffset,
		GameYOffset: ctx.GameYOffset,

		ViewportWidth:  config.ViewportWidth,
		ViewportHeight: config.ViewportHeight,

		CameraX: config.CameraX,
		CameraY: config.CameraY,

		MapOffsetX: mapOffsetX,
		MapOffsetY: mapOffsetY,

		MapWidth:   config.MapWidth,
		MapHeight:  config.MapHeight,
		CellAspect: config.CellAspect,

		ScreenWidth:  ctx.Width,
		ScreenHeight: ctx.Height,

		WindowOpen:   ctx.IsOverlayActive(),
		OcclusionDim: ctx.OcclusionDim.Load(),
		DimPause:     ctx.DimPause.Load(),
		DimMenu:      ctx.DimMenu.Load(),
	}
}

// IsInMap reports whether a coordinate names a cell the simulation owns.
// A centered map leaves margin inside the viewport that projects like a map cell
// but belongs to no cell, so visibility answers are gated on this first.
func (rc *RenderContext) IsInMap(mapX, mapY int) bool {
	return mapX >= 0 && mapX < rc.MapWidth && mapY >= 0 && mapY < rc.MapHeight
}

// PlayfieldViewportRect returns the map's extent in viewport coordinates.
// It is the whole viewport when the camera crops a larger map, and the centered
// sub-rectangle when the map is smaller than the viewport.
func (rc *RenderContext) PlayfieldViewportRect() Rect {
	r := RectWH(rc.MapOffsetX, rc.MapOffsetY,
		min(rc.MapWidth, rc.ViewportWidth), min(rc.MapHeight, rc.ViewportHeight))
	return r.Intersect(RectWH(0, 0, rc.ViewportWidth, rc.ViewportHeight))
}

// PlayfieldRect returns the map's extent in screen coordinates: every cell a
// simulation coordinate can legitimately reach this frame. The compositor takes
// it as the clip for simulation layers.
func (rc *RenderContext) PlayfieldRect() Rect {
	return rc.PlayfieldViewportRect().Translate(rc.GameXOffset, rc.GameYOffset)
}

// GameAreaRect returns the viewport's extent in screen coordinates. The part of
// it outside PlayfieldRect is the non-playable margin.
func (rc *RenderContext) GameAreaRect() Rect {
	return RectWH(rc.GameXOffset, rc.GameYOffset, rc.ViewportWidth, rc.ViewportHeight)
}

// FrameRect returns the game area with the row gutter beside it and the column
// gutter below it. The part outside PlayfieldRect is the void, so a gutter cell
// beside an unreachable row or column reads as the margin it borders.
func (rc *RenderContext) FrameRect() Rect {
	a := rc.GameAreaRect()
	return Rect{X0: 0, Y0: a.Y0, X1: a.X1, Y1: a.Y1 + 1}
}

// StartStep is a step of the launch on the start screen: what it does and, for one
// that counts its way, how far it is, from 0 to 1, drawn as a bar; a negative Share
// counts nothing
type StartStep struct {
	Text  string
	Share float64
}

// StartLayout is where the start screen's parts stand: the mark, the button its
// prompt reads on, under it the round one that asks to reset an identity, the rows
// of the launch's steps, and the window that button opens with its two buttons. A
// part with no room, or not shown, is empty. The renderer draws by it and a click
// is read by it.
type StartLayout struct {
	Mark, Button, Identity Rect
	Steps                  Rect // a row a step, the width of the screen
	Ask, AskYes, AskNo     Rect
	AskLines               int // the rows the window's text wraps to
}

// LayStart lays the start screen out on the w by h cells above the status bar, a
// cell aspect tall for one wide: the mark centered at StartLogoShare of the shorter
// side, moved up or shrunk for what stands under it, the prompt of label cells on
// its button, the identity button and its window where each is shown, and steps
// rows after a gap; lines is the rows the window's text takes at its width.
func LayStart(w, h int, aspect vmath.Aspect, label int, identity, ask bool, lines func(width int) int, steps int) StartLayout {
	var l StartLayout
	label = min(label, w-2*parameter.StartButtonPadX)
	bw, bh := label+2*parameter.StartButtonPadX, 3
	if label <= 0 {
		bw, bh = 0, 0
	}
	id, st := 0, 0 // the rows the identity button and the steps take under the prompt's
	if identity && bh > 0 {
		id = 3
	}
	if steps > 0 {
		st = 1 + steps
	}
	under := id + st
	lh := int(math.Round(parameter.StartLogoShare * min(float64(h), float64(w)*float64(aspect))))
	lh = min(lh, h-bh-under-parameter.StartPromptGap)
	if lh < parameter.StartLogoMinRows || aspect <= 0 {
		lh = 0
	}
	top, gap := (h-lh)/2, 0
	if lh > 0 {
		gap = parameter.StartPromptGap
		top = min(top, h-lh-gap-bh-under)
		lw := int(math.Round(float64(lh) / float64(aspect)))
		l.Mark = RectWH((w-lw)/2, top, lw, lh)
	} else {
		top = (h - bh - under) / 2
	}
	if bh > 0 {
		l.Button = RectWH((w-bw)/2, top+lh+gap, bw, bh)
	}
	if id > 0 && l.Button.Y1+id <= h && w >= parameter.StartIdentityWidth {
		l.Identity = RectWH((w-parameter.StartIdentityWidth)/2, l.Button.Y1, parameter.StartIdentityWidth, id)
	}
	if at := top + lh + gap + bh + id + 1; st > 0 && at+steps <= h {
		l.Steps = RectWH(0, at, w, steps)
	}
	if !ask {
		return l
	}
	// The window: a frame, its title, a gap, the text, a gap, the buttons' row
	aw := min(parameter.StartAskWidth, w-2)
	if aw < len(parameter.StartAskYes)+len(parameter.StartAskNo)+10 {
		return l
	}
	l.AskLines = lines(aw - 4)
	ah := l.AskLines + 6
	if ah > h {
		return l
	}
	l.Ask = RectWH((w-aw)/2, (h-ah)/2, aw, ah)
	yes, no := len(parameter.StartAskYes)+4, len(parameter.StartAskNo)+4
	at := l.Ask.X0 + (aw-yes-no-2)/2
	l.AskYes = RectWH(at, l.Ask.Y1-2, yes, 1)
	l.AskNo = RectWH(at+yes+2, l.Ask.Y1-2, no, 1)
	return l
}

// StartHelpRect is the start screen's help button with its label, in the top right
// corner of a screen width columns wide; a click on it opens help rather than the game
func StartHelpRect(width int, label string) Rect {
	w := utf8.RuneCountInString(label) + 4 // a frame and a space either side
	return RectWH(width-parameter.StartHelpMarginX-w, parameter.StartHelpMarginY, w, 3)
}

// MapToViewport converts map coordinates to viewport-relative coordinates
// Returns (vx, vy, visible) where visible=false if the coordinate is outside the
// map or outside viewport bounds. The projection is returned either way, so a
// caller anchoring a shape on an off-map center can still use it.
func (rc *RenderContext) MapToViewport(mapX, mapY int) (int, int, bool) {
	vx := mapX - rc.CameraX + rc.MapOffsetX
	vy := mapY - rc.CameraY + rc.MapOffsetY
	visible := rc.IsInMap(mapX, mapY) &&
		vx >= 0 && vx < rc.ViewportWidth && vy >= 0 && vy < rc.ViewportHeight
	return vx, vy, visible
}

// IsInViewport checks if map coordinate is a map cell within the visible viewport
func (rc *RenderContext) IsInViewport(mapX, mapY int) bool {
	_, _, visible := rc.MapToViewport(mapX, mapY)
	return visible
}

// ViewportToScreen converts viewport-relative coordinates to screen coordinates
func (rc *RenderContext) ViewportToScreen(vx, vy int) (int, int) {
	return vx + rc.GameXOffset, vy + rc.GameYOffset
}

// MapToScreen converts map coordinates directly to screen coordinates
// Returns (sx, sy, visible) where visible=false if the coordinate is outside the
// map or outside the viewport, which together are the cells PlayfieldRect covers
func (rc *RenderContext) MapToScreen(mapX, mapY int) (int, int, bool) {
	vx, vy, visible := rc.MapToViewport(mapX, mapY)
	if !visible {
		return 0, 0, false
	}
	return vx + rc.GameXOffset, vy + rc.GameYOffset, true
}

// VisibleMapBounds returns the map coordinate range currently visible in viewport
// Returns (minX, minY, maxX, maxY) clamped to map bounds
func (rc *RenderContext) VisibleMapBounds() (int, int, int, int) {
	minX := rc.CameraX
	minY := rc.CameraY
	maxX := rc.CameraX + rc.ViewportWidth - 1 - rc.MapOffsetX*2
	maxY := rc.CameraY + rc.ViewportHeight - 1 - rc.MapOffsetY*2

	// Clamp to map bounds
	if minX < 0 {
		minX = 0
	}
	if minY < 0 {
		minY = 0
	}
	if maxX >= rc.MapWidth {
		maxX = rc.MapWidth - 1
	}
	if maxY >= rc.MapHeight {
		maxY = rc.MapHeight - 1
	}

	return minX, minY, maxX, maxY
}

// CursorViewportPos returns cursor position in viewport coordinates
func (rc *RenderContext) CursorViewportPos() (int, int) {
	return rc.CursorX - rc.CameraX + rc.MapOffsetX, rc.CursorY - rc.CameraY + rc.MapOffsetY
}
