package renderer

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/status"
)

// statusItem is one right-aligned run of status bar cells
type statusItem struct {
	text string
	fg   color.RGB
	bg   color.RGB
}

// with returns the item's colors around text
func (s statusItem) with(text string) statusItem {
	s.text = text
	return s
}

// statusText is one item's text as last formatted, with the values it shows, so a
// frame formats an item only when its value changed
type statusText struct {
	key  int64
	a, b string
	text string
}

// hold returns the text for key, a and b, formatting anew only when they changed
func (t *statusText) hold(key int64, a, b string, format func() string) string {
	if t.text == "" || key != t.key || a != t.a || b != t.b {
		t.key, t.a, t.b, t.text = key, a, b, format()
	}
	return t.text
}

// boostLabels is what the bar calls each lit boost, the surge by the name the boost
// had before it had kinds
var boostLabels = func() (labels [component.BoostKindCount]string) {
	for kind, spec := range component.BoostSpecs {
		labels[kind] = strings.ToUpper(spec.Name[:1]) + spec.Name[1:]
	}
	labels[component.BoostSurge] = "Boost"
	return labels
}()

// tenths keys a duration in seconds by the one decimal its text shows
func tenths(seconds float64) int64 { return int64(math.Round(seconds * 10)) }

// secondsText shows a duration keyed by tenths, its whole seconds grouped as a tick count's
func secondsText(t int64) string { return fmt.Sprintf("%s.%ds", status.FormatTicker(t/10), t%10) }

// announceBand is an announcement's colors on the line: its text's own, and the band
// that crosses it, blending from the text's color through mid to crest at its middle.
// stepped takes the nearest of the three instead, where entries do not blend.
type announceBand struct {
	text, mid, crest color.RGB
	stepped          bool
}

// at is the band's color u of its reach from its middle, the text's own from 1 on
func (b *announceBand) at(u float64) color.RGB {
	switch {
	case u >= 1:
		return b.text
	case b.stepped:
		return [3]color.RGB{b.crest, b.mid, b.text}[int(u*3)]
	case u < 0.5:
		return b.crest.Lerp(b.mid, u*2)
	}
	return b.mid.Lerp(b.text, u*2-1)
}

// messageInk colors a message's cells on the bar's own background: fg, or while an
// announcement's band crosses it the band's colors about middle, which counts the
// message's cells from its first whichever row a cell is drawn on
type messageInk struct {
	fg     color.RGB
	band   *announceBand
	middle float64
}

// at is the color of the message's cell i
func (k messageInk) at(i int) color.RGB {
	if k.band == nil {
		return k.fg
	}
	return k.band.at(math.Abs(float64(i)-k.middle) / parameter.StatusAnnounceSweepReach)
}

// statusPalette holds the status bar's colors. TrueColor takes the theme's, and so does an
// emulator in 256 colors, through xterm's cube; a text console takes fixed entries, each apart
// from the items beside it and with the text that reads best on it, since a theme color could
// land on any of eight backgrounds, black included.
type statusPalette struct {
	audio            [4]statusItem // by channel mask
	mode             [5]statusItem // normal, visual, insert, search, command
	net              [3]statusItem // by severity
	wait, speed      statusItem
	alarm            statusItem // a pending step, a breakpoint, the multiplier, a recording
	energy, negative statusItem
	blink            [5]statusItem // by blink type 1-4, then white
	energyError      color.RGB
	boost            statusItem
	apm, gt, fps     statusItem
	label            statusItem // the color mode, text included
	announce         announceBand
	phase            func(index, total int64) statusItem
}

func statusPaletteTrueColor() *statusPalette {
	on := func(bg color.RGB) statusItem { return statusItem{fg: visual.RgbBlack, bg: bg} }
	text := func(bg color.RGB) statusItem { return statusItem{fg: visual.RgbStatusText, bg: bg} }
	return &statusPalette{
		audio: [4]statusItem{
			on(visual.RgbAudioBothOff), on(visual.RgbAudioEffectsOnly), on(visual.RgbAudioMusicOnly), on(visual.RgbAudioBothOn),
		},
		mode: [5]statusItem{
			text(visual.RgbModeNormalBg), text(visual.RgbModeVisualBg), text(visual.RgbModeInsertBg),
			text(visual.RgbModeSearchBg), text(visual.RgbModeCommandBg),
		},
		net:         [3]statusItem{on(visual.RgbNetGoodBg), on(visual.RgbNetWarnBg), on(visual.RgbNetBadBg)},
		wait:        on(visual.RgbGtBg),
		speed:       on(visual.RgbGtBg),
		alarm:       on(visual.RgbCursorError),
		energy:      on(visual.RgbEnergyBg),
		negative:    statusItem{fg: visual.RgbEnergyBg, bg: visual.RgbBlack},
		energyError: visual.RgbCursorError,
		boost:       text(visual.RgbBoostBg),
		apm:         on(visual.RgbApmBg),
		gt:          on(visual.RgbGtBg),
		fps:         on(visual.RgbFpsBg),
		label:       on(visual.RgbColorModeIndicator).with(" TC "),
		announce: announceBand{
			text: visual.RgbStatusAnnounce, mid: visual.RgbStatusAnnounceMid, crest: visual.RgbStatusAnnounceCrest,
		},
		blink: [5]statusItem{
			on(visual.RgbEnergyBlinkBlue), on(visual.RgbEnergyBlinkGreen), on(visual.RgbEnergyBlinkRed),
			on(visual.RgbGlyphGold), on(visual.RgbEnergyBlinkWhite),
		},
		phase: func(index, total int64) statusItem {
			return on(render.RainbowIndexColor(index, total, visual.RgbModeNormalBg))
		},
	}
}

// statusPalette256 names console entries; the audio letter is drawn on the bar's own black, so it
// needs no background apart from the mode beside it
func statusPalette256(c *render.Console) *statusPalette {
	on := func(bg uint8) statusItem { return statusItem{fg: c.Color(c.TextOn(bg)), bg: c.Color(bg)} }
	letter := func(fg uint8) statusItem { return statusItem{fg: c.Color(fg), bg: visual.RgbBackground} }
	phase := on(visual.ConBlue)
	return &statusPalette{
		audio: [4]statusItem{
			letter(visual.ConBrightRed), letter(visual.ConBrightGreen), letter(visual.ConBrightYellow), letter(visual.ConBrightCyan),
		},
		mode: [5]statusItem{
			on(visual.ConCyan), on(visual.ConYellow), on(visual.ConGreen), on(visual.ConWhite), on(visual.ConMagenta),
		},
		net:         [3]statusItem{on(visual.ConGreen), on(visual.ConYellow), on(visual.ConRed)},
		wait:        on(visual.ConYellow),
		speed:       on(visual.ConYellow),
		alarm:       on(visual.ConRed),
		energy:      on(visual.ConWhite),
		negative:    letter(visual.ConBrightWhite),
		energyError: c.Color(visual.ConRed),
		boost:       on(visual.ConMagenta),
		apm:         on(visual.ConGreen),
		gt:          on(visual.ConYellow),
		fps:         on(visual.ConCyan),
		label:       on(visual.ConWhite).with(" 256 "),
		announce: announceBand{
			text: c.Color(visual.StatusAnnounce256), mid: c.Color(visual.StatusAnnounceMid256),
			crest: c.Color(visual.StatusAnnounceCrest256), stepped: true,
		},
		blink: [5]statusItem{
			on(visual.ConBlue), on(visual.ConGreen), on(visual.ConRed), on(visual.ConYellow), on(visual.ConWhite),
		},
		phase: func(int64, int64) statusItem { return phase },
	}
}

// StatusBarRenderer draws the status bar, the two rows at the bottom on every host:
// the status items across the whole width, then the mode, the key cell and the line
// a player types on and reads messages from, which no item ever narrows
type StatusBarRenderer struct {
	gameCtx *engine.GameContext
	pal     *statusPalette
	exact   bool // an emulator in 256 colors: the bar keeps truecolor's colors, see Render

	// Sound/Audio indicator
	statAudioMask *atomic.Int64

	// Cached metric pointers (zero-lock reads)
	statFPS   *atomic.Int64
	statAPM   *atomic.Int64
	statTicks *atomic.Int64

	// Time control telemetry
	statSpeed *status.AtomicString
	statStep  *atomic.Int64
	statBreak *status.AtomicString

	// The session, in the one badge networkItem renders. The rest of the
	// measurements behind it — jitter, cadence, keyframe interval, byte rate, the
	// map latch — are read in the status snapshot and in :session, not here.
	statNet         *status.AtomicString
	statStale       *atomic.Bool
	statPaceLate    *atomic.Int64
	statRTT         *atomic.Int64
	statLoss        *atomic.Int64
	statHostLost    *atomic.Bool
	statHostLosses  *atomic.Int64
	statRelayLost   *atomic.Bool
	statMigrating   *atomic.Bool
	statCadence     *atomic.Int64
	statConstrained *atomic.Bool
	statFloor       *atomic.Bool
	statRejoin      *atomic.Int64

	// FSM telemetry
	statFSMName    *status.AtomicString
	statFSMElapsed *atomic.Int64
	statFSMMaxDur  *atomic.Int64
	statFSMIndex   *atomic.Int64
	statFSMTotal   *atomic.Int64

	// Energy telemetry
	statDamageMultiplier *atomic.Int64

	// The session cell as last drawn, and when; and since when it has said down.
	// See networkItem.
	netHeld   statusItem
	netHeldAt time.Time
	downSince time.Time
	// The host losses counted when last drawn, and when one more was first seen
	lossesSeen int64
	lostSince  time.Time

	// Scratch the bar reuses frame to frame, and each item's text as last formatted
	items  []statusItem
	widths []int
	slots  []int
	runes  []rune

	phaseText, energyText, damageText              statusText
	boostText                                      [component.BoostKindCount]statusText
	apmText, gtText, fpsText, recordText, timeText statusText
}

// NewStatusBarRenderer creates a status bar renderer
func NewStatusBarRenderer(gameCtx *engine.GameContext) *StatusBarRenderer {
	statusReg := gameCtx.World.Resources.Status

	r := &StatusBarRenderer{
		gameCtx: gameCtx,
		pal:     statusPaletteTrueColor(),

		statAudioMask: statusReg.Ints.Get("audio.mask"),

		statFPS:   statusReg.Ints.Get("engine.fps"),
		statAPM:   statusReg.Ints.Get("engine.music_apm"), // the rate music follows, not the minute's sum
		statTicks: statusReg.Ints.Get("engine.ticks"),

		statSpeed:      statusReg.Strings.Get("engine.speed"),
		statStep:       statusReg.Ints.Get("engine.step"),
		statBreak:      statusReg.Strings.Get("engine.breakpoint"),
		statNet:        statusReg.Strings.Get("network.state"),
		statStale:      statusReg.Bools.Get("network.stale"),
		statPaceLate:   statusReg.Ints.Get("network.pace_late_ticks"),
		statRTT:        statusReg.Ints.Get("network.link_rtt_ms"),
		statLoss:       statusReg.Ints.Get("network.link_loss_pct"),
		statHostLost:   statusReg.Bools.Get("network.host_lost"),
		statHostLosses: statusReg.Ints.Get("network.host_losses"),
		statRelayLost:  statusReg.Bools.Get("network.relay_lost"),
		statMigrating:  statusReg.Bools.Get("network.migrating"),

		statCadence:     statusReg.Ints.Get("snapshot.cadence_ticks"),
		statConstrained: statusReg.Bools.Get("snapshot.cadence_constrained"),
		statFloor:       statusReg.Bools.Get("snapshot.cadence_floor_breached"),
		statRejoin:      statusReg.Ints.Get("network.rejoin_attempts"),

		statFSMName:    statusReg.Strings.Get("fsm.state"),
		statFSMElapsed: statusReg.Ints.Get("fsm.elapsed"),
		statFSMMaxDur:  statusReg.Ints.Get("fsm.max_duration"),
		statFSMIndex:   statusReg.Ints.Get("fsm.state_index"),
		statFSMTotal:   statusReg.Ints.Get("fsm.state_count"),

		statDamageMultiplier: statusReg.Ints.Get("energy.damage_multiplier"),
	}
	r.lossesSeen = r.statHostLosses.Load() // a loss before this bar is none of its news
	switch cfg := gameCtx.World.Resources.Config; {
	case cfg.ColorMode != terminal.ColorMode256:
	case cfg.TextConsole:
		r.pal = statusPalette256(render.ConsoleFor(cfg.ConsolePalette))
	default:
		r.pal.label, r.exact = r.pal.label.with(" 256 "), true
	}
	return r
}

// Render implements SystemRenderer
func (r *StatusBarRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	buf.SetWriteMask(visual.MaskUI)
	itemsY := ctx.GameYOffset + ctx.ViewportHeight + 1
	lineY := itemsY + parameter.StatusRows - 1
	if lineY >= ctx.ScreenHeight {
		return
	}
	for y := itemsY; y <= lineY; y++ {
		for x := range ctx.ScreenWidth {
			buf.SetWithBg(x, y, ' ', visual.RgbBackground, visual.RgbBackground)
		}
	}
	// An emulator's theme would draw the console's entries as it likes; the cube it shows as is
	if r.exact {
		buf.KeepExact(render.RectWH(0, itemsY, ctx.ScreenWidth, lineY-itemsY+1))
	}

	realNow := r.gameCtx.TimeCtl.RealTime()

	// === BUILD ITEMS, BY PRIORITY ===

	items := r.items[:0]

	// Priority 0: one cell for the whole session. See networkItem.
	if item, ok := r.networkItem(); ok {
		items = append(items, item)
	}
	// Time control is absent at real time with nothing pending.
	if item, ok := r.timeItem(); ok {
		items = append(items, item)
	}

	// Priority 1: FSM Phase
	phaseName := r.statFSMName.Load()
	if phaseName != "" {
		elapsed := time.Duration(r.statFSMElapsed.Load())
		maxDur := time.Duration(r.statFSMMaxDur.Load())
		phaseIdx := r.statFSMIndex.Load()
		phaseTotal := r.statFSMTotal.Load()

		var timerVal float64
		if maxDur > 0 {
			remaining := max(maxDur-elapsed, 0)
			timerVal = remaining.Seconds()
		} else {
			timerVal = elapsed.Seconds()
		}

		t := tenths(timerVal)
		text := r.phaseText.hold(t, phaseName, "", func() string {
			return fmt.Sprintf(" %s: %s ", phaseName, secondsText(t))
		})
		items = append(items, r.pal.phase(phaseIdx, phaseTotal).with(text))
	}

	// Priority 2: Energy
	playerEntity := r.gameCtx.World.Resources.Player.Viewed() // a spectator reads the player it follows
	energyComp, hasEnergy := r.gameCtx.World.Components.Energy.GetPtr(playerEntity)
	var energyVal int64
	if hasEnergy {
		energyVal = energyComp.Current
	}
	energy := r.pal.energy
	if energyVal < 0 {
		energy = r.pal.negative
	}

	view, hasView := r.gameCtx.World.Components.CursorView.GetPtr(playerEntity)
	if hasView && view.BlinkActive && view.BlinkRemaining > 0 {
		switch typeCode := view.BlinkType; {
		case typeCode == 0:
			energy.fg = r.pal.energyError
		case typeCode > 0 && typeCode < len(r.pal.blink):
			energy = r.pal.blink[typeCode-1]
		default:
			energy = r.pal.blink[len(r.pal.blink)-1]
		}
	}
	items = append(items, energy.with(r.energyText.hold(energyVal, "", "", func() string {
		return fmt.Sprintf(" Energy: %s ", status.FormatCount(energyVal))
	})))

	// Priority 3: Damage Multiplier (cycle scaling)
	dmgMult := r.statDamageMultiplier.Load()
	if dmgMult > 1 {
		items = append(items, r.pal.alarm.with(r.damageText.hold(dmgMult, "", "", func() string {
			return fmt.Sprintf(" x%s ", status.FormatCount(dmgMult))
		})))
	}

	// Priority 4: Boosts (conditional), each lit kind by the time it has left
	if boost, ok := r.gameCtx.World.Components.Boost.GetPtr(playerEntity); ok {
		for kind := range component.BoostKindCount {
			if !boost.Lit(kind) {
				continue
			}
			t := tenths(boost.Remaining[kind].Seconds())
			items = append(items, r.pal.boost.with(r.boostText[kind].hold(t, "", "", func() string {
				return fmt.Sprintf(" %s: %s ", boostLabels[kind], secondsText(t))
			})))
		}
	}

	// Priority 5-8: Metrics (lowest priority, dropped first)
	apm, ticks, fps := r.statAPM.Load(), r.statTicks.Load(), r.statFPS.Load()
	items = append(items,
		r.pal.apm.with(r.apmText.hold(apm, "", "", func() string { return fmt.Sprintf(" APM: %d ", apm) })),
		r.pal.gt.with(r.gtText.hold(ticks, "", "", func() string { return fmt.Sprintf(" GT: %s ", status.FormatTicker(ticks)) })),
		r.pal.fps.with(r.fpsText.hold(fps, "", "", func() string { return fmt.Sprintf(" FPS: %d ", fps) })),
		r.pal.label,
	)
	r.items = items
	// The start screen's page is no game yet: its row stays clear for a message to rise into
	if !ctx.StartScreen {
		r.renderItems(buf, itemsY, ctx.ScreenWidth, items)
	}

	// === THE LINE: AUDIO, MODE, KEYS, THEN INPUT OR A MESSAGE ===
	// A keyboard covering it leaves the left half the host repeats above it
	width := ctx.ScreenWidth
	if ctx.StatusCovered {
		width /= 2
	}
	x := 0

	// Audio state indicator; -1 = no audio resource
	if mv := r.statAudioMask.Load(); mv >= 0 {
		mask := uint8(mv) & parameter.AudioChanAll
		audio := r.pal.audio[mask]
		for _, ch := range parameter.AudioText[mask] {
			if x >= width {
				return
			}
			buf.SetWithBg(x, lineY, ch, audio.fg, audio.bg)
			x++
		}
	}

	// Mode indicator
	var modeText string
	var mode statusItem
	if r.gameCtx.IsSearchMode() {
		modeText, mode = parameter.ModeTextSearch, r.pal.mode[3]
	} else if r.gameCtx.IsCommandMode() {
		modeText, mode = parameter.ModeTextCommand, r.pal.mode[4]
	} else if r.gameCtx.IsInsertMode() {
		modeText, mode = parameter.ModeTextInsert, r.pal.mode[2]
	} else if r.gameCtx.IsVisualMode() {
		modeText, mode = parameter.ModeTextVisual, r.pal.mode[1]
	} else {
		modeText, mode = parameter.ModeTextNormal, r.pal.mode[0]
	}
	for _, ch := range modeText {
		if x >= width {
			return
		}
		buf.SetWithBg(x, lineY, ch, mode.fg, mode.bg)
		x++
	}

	// Macro recording indicator
	if r.gameCtx.MacroRecording.Load() {
		label := r.gameCtx.MacroRecordingLabel.Load()
		recText := r.recordText.hold(int64(label), "", "", func() string {
			return fmt.Sprintf("%s: %c ", parameter.ModeTextRecord, label)
		})
		recX := x - len(modeText)
		for i, ch := range recText {
			if recX+i < width {
				buf.SetWithBg(recX+i, lineY, ch, r.pal.alarm.fg, r.pal.alarm.bg)
			}
		}
	}

	// The key cell keeps its width while empty, so a message after it never moves and
	// never shares its space or its time with the keys. Typed input starts at the gap.
	leftEndX := x + 1
	if !r.gameCtx.IsSearchMode() && !r.gameCtx.IsCommandMode() {
		keys := r.gameCtx.GetLastCommand()
		for extra := utf8.RuneCountInString(keys) - parameter.StatusKeyWidth; extra > 0; extra-- {
			_, size := utf8.DecodeRuneInString(keys)
			keys = keys[size:]
		}
		i := 0
		for _, ch := range keys {
			if leftEndX+i < width {
				buf.SetWithBg(leftEndX+i, lineY, ch, visual.RgbLastCommandText, visual.RgbBackground)
			}
			i++
		}
		leftEndX += parameter.StatusKeyWidth + 1
	}

	// === INPUT WITH ITS CURSOR, OR THE MESSAGE SHOWN ===
	textWidth := max(width-leftEndX, 0)
	shown, kind, age := r.gameCtx.ShownStatus(realNow.UnixNano())
	ink := messageInk{fg: visual.RgbStatusMessageText}
	announced := shown != "" && kind == parameter.StatusAnnounce
	if announced {
		ink = r.announceInk(age, utf8.RuneCountInString(shown))
	}
	typed, line := true, r.gameCtx.GetLine()
	switch {
	case r.gameCtx.IsSearchMode():
		r.renderInput(buf, lineY, leftEndX, textWidth, "/"+line.Text, visual.RgbSearchInputText, line.Cursor+1)
	case r.gameCtx.IsCommandMode():
		r.renderInput(buf, lineY, leftEndX, textWidth, ":"+line.Text, visual.RgbCommandInputText, line.Cursor+1)
	default:
		typed = false
		held := cmp.Or(ctx.Prompt, r.gameCtx.StatusGoal())
		if ctx.StartScreen {
			held = "" // the start screen's button asks, and shows no game a goal is for
		}
		msg, rest := r.runesOf(cmp.Or(shown, held)), 0
		// One longer than its room rises onto the items' row while it shows, as vim's
		// long message rises over the window, and ends here; a keyboard hides that row
		if len(msg) > textWidth && !ctx.StatusCovered {
			head := spill(msg, ctx.ScreenWidth, textWidth)
			r.clearRow(buf, itemsY, ctx.ScreenWidth)
			r.renderStatusMessage(buf, itemsY, 0, ctx.ScreenWidth, head, ink, 0)
			rest = len(head)
		}
		r.renderStatusMessage(buf, lineY, leftEndX, textWidth, msg[rest:], ink, rest)
	}
	// Typing takes the line, not the server's word: an announcement rides the items'
	// row until the line is its own again
	if typed && announced && !ctx.StatusCovered {
		r.clearRow(buf, itemsY, ctx.ScreenWidth)
		r.renderStatusMessage(buf, itemsY, 0, ctx.ScreenWidth, r.runesOf(shown), ink, 0)
	}
}

// announceInk colors an announcement of n cells age after its posting: its text's
// color, under a band that crosses it start to end in each StatusAnnounceSweepDuration,
// from a reach before its first cell to a reach past its last, for StatusFlashDuration;
// then its text's color alone
func (r *StatusBarRenderer) announceInk(age time.Duration, n int) messageInk {
	ink := messageInk{fg: r.pal.announce.text}
	if age < parameter.StatusFlashDuration {
		crossed := float64(age%parameter.StatusAnnounceSweepDuration) / float64(parameter.StatusAnnounceSweepDuration)
		ink.band = &r.pal.announce
		ink.middle = crossed*float64(n+2*parameter.StatusAnnounceSweepReach) - parameter.StatusAnnounceSweepReach
	}
	return ink
}

// clearRow blanks a row of the bar for a message to take whole
func (r *StatusBarRenderer) clearRow(buf *render.RenderBuffer, y, width int) {
	for x := range width {
		buf.SetWithBg(x, y, ' ', visual.RgbBackground, visual.RgbBackground)
	}
}

// spill is the head of a message for a row width wide, the rest going where room
// is left: all of it when it fits, else up to the last space or slash whose rest
// still fits the room, so a path breaks between directories, else the row full
func spill(msg []rune, width, room int) []rune {
	if len(msg) <= width {
		return msg
	}
	for i := width; i > 0 && len(msg)-i <= room; i-- {
		if msg[i-1] == ' ' || msg[i-1] == '/' {
			return msg[:i]
		}
	}
	return msg[:width]
}

// renderInput is typed input and, unless an overlay holds the keys, its blinking
// cursor: a block past the end, the character under it cut out of the block within
func (r *StatusBarRenderer) renderInput(buf *render.RenderBuffer, y, startX, maxWidth int, text string, fg color.RGB, cursorPos int) {
	runes := r.runesOf(text)
	cursorPos = max(0, min(cursorPos, len(runes)))
	cursorX := r.renderInputText(buf, y, startX, maxWidth, runes, fg, cursorPos)
	if r.gameCtx.IsOverlayActive() || !cursorShown(r.gameCtx) || cursorX >= startX+maxWidth {
		return
	}
	if cursorPos < len(runes) {
		buf.SetWithBg(cursorX, y, runes[cursorPos], visual.RgbStatusCursorBg, visual.RgbCursor)
		return
	}
	buf.SetWithBg(cursorX, y, parameter.CursorChar, visual.RgbCursor, visual.RgbStatusCursorBg)
}

// cursorShown is the blink phase every typing cursor shares, the command line's and
// the overlay's; it runs on wall time, so it blinks on while the world is paused
func cursorShown(gameCtx *engine.GameContext) bool {
	return gameCtx.TimeCtl.RealTime().UnixNano()/int64(parameter.CursorBlinkDuration)%2 == 0
}

// renderItems lays the items out across the row edge to edge: as many as fit, in
// priority order, each in a slot at least its width. The slots are as equal as
// those widths allow, so an item's edges move when the items shown change, not
// when a value grows by a digit; its text is centered on its own colors.
func (r *StatusBarRenderer) renderItems(buf *render.RenderBuffer, y, width int, items []statusItem) {
	widths, used := r.widths[:0], 0
	for _, item := range items {
		w := utf8.RuneCountInString(item.text)
		if used+w > width {
			break
		}
		widths, used = append(widths, w), used+w
	}
	r.widths = widths
	if len(widths) == 0 {
		return
	}
	// Water-filling: an item wider than an equal share keeps its width, and the
	// rest share what is left, until every share holds the item given it
	slots := append(r.slots[:0], widths...)
	r.slots = slots
	fixed, left, open := 0, width, len(slots)
	for open > 0 {
		share, grew := left/open, false
		for i, w := range widths {
			if fixed&(1<<i) == 0 && w > share {
				fixed, left, open, grew = fixed|1<<i, left-w, open-1, true
			}
		}
		if !grew {
			break
		}
	}
	extra := 0
	if open > 0 {
		extra = left % open
	}
	for i := range slots {
		if fixed&(1<<i) == 0 {
			slots[i] = left / open
			if extra > 0 {
				slots[i]++
				extra--
			}
		}
	}
	x := 0
	for i, slot := range slots {
		item := items[i]
		for j := range slot {
			buf.SetWithBg(x+j, y, ' ', item.fg, item.bg)
		}
		at := x + (slot-widths[i])/2
		for _, ch := range item.text {
			buf.SetWithBg(at, y, ch, item.fg, item.bg)
			at++
		}
		x += slot
	}
}

// networkItem is the badge as drawn, held for StatusNetworkHoldDuration: its inputs
// move on the correction cadence and its width reflows every item beside it, so
// unheld it repaints faster than it can be read. A host lost or a link gone down
// flashes first, for StatusFlashDuration, whatever the session became meanwhile: a
// run its server ended plays on alone at once, and would show nothing of the loss.
func (r *StatusBarRenderer) networkItem() (statusItem, bool) {
	now := r.gameCtx.TimeCtl.RealTime() // [wall] readability, not simulation
	state, ok := r.networkShown()
	// One more loss than was counted; a count a new game set back is none
	if n := r.statHostLosses.Load(); n > r.lossesSeen {
		r.lossesSeen, r.lostSince = n, now
	} else {
		r.lossesSeen = n
	}
	// A link that went down is news for a while, then noise beside a solo game; a lost
	// host or relay or a succession stays news for as long as it lasts, the link's own
	// time running beneath it
	if down := ok && state == "down"; !down {
		r.downSince = time.Time{}
	} else if r.downSince.IsZero() {
		r.downSince = now
	} else if now.Sub(r.downSince) >= parameter.StatusNetworkDownDuration {
		ok = r.sessionLost()
	}
	// A succession's own badge outranks the loss that opened it, flash and all
	if !r.statMigrating.Load() {
		text, since := " Host lost ", r.lostSince
		if !r.statHostLost.Load() && !r.downSince.IsZero() && r.downSince.After(since) {
			text, since = " Net: down ", r.downSince
			if r.statRelayLost.Load() {
				text = " Relay lost "
			}
		}
		if age := now.Sub(since); !since.IsZero() && age < parameter.StatusFlashDuration {
			r.netHeld = statusItem{}
			return r.pal.net[flashSeverity(age)].with(text), true
		}
	}
	switch {
	case !ok:
		r.netHeld = statusItem{}
		return statusItem{}, false
	case r.netHeld.text == "" || now.Sub(r.netHeldAt) >= parameter.StatusNetworkHoldDuration:
		r.netHeld, _ = r.networkBadge()
		r.netHeldAt = now
	}
	return r.netHeld, true
}

// flashSeverity is the badge's colors age into a flash: failing and degrading turn
// about, each on its own background with the text that reads on it
func flashSeverity(age time.Duration) int {
	if age/parameter.StatusFlashHalf%2 == 0 {
		return severityFailing
	}
	return severityDegrading
}

// networkShown reports whether the session shows a badge, and the link state it
// reads: none for a run with no link, nor for one hosting where nobody can dial, nor for
// one whose every link is to a bot of its own, which no network carries.
func (r *StatusBarRenderer) networkShown() (state string, ok bool) {
	state = r.statNet.Load()
	return state, r.sessionLost() ||
		state != "" && state != "off" && state != "idle" && !r.gameCtx.World.Session().SeatsOnly
}

// sessionLost reports a run without its host, whatever its links read: the host or the
// relay it was reached through is lost, or a succession is open.
func (r *StatusBarRenderer) sessionLost() bool {
	return r.statMigrating.Load() || r.statHostLost.Load() || r.statRelayLost.Load()
}

// networkBadge is the session in one badge: the round trip, which is the reading
// a player already has from every other networked game, colored by how well this
// instance is keeping up, and at most one qualifier. A worse fact hides a lesser
// one; the numbers behind them are in :session and the status snapshot.
func (r *StatusBarRenderer) networkBadge() (statusItem, bool) {
	state, ok := r.networkShown()
	if !ok {
		return statusItem{}, false
	}
	// A succession in progress outranks the loss that opened it, and stays a fixed
	// number of ticks past the handoff, so the two states a player reads are either
	// side of it. The count is the reconnect walking the candidate list.
	if r.statMigrating.Load() {
		text := " Migrating "
		if n := r.statRejoin.Load(); n > 0 {
			text = fmt.Sprintf(" Migrating %d ", n)
		}
		return r.pal.net[severityDegrading].with(text), true
	}
	// Losing the authority with no succession open outranks everything else, including the
	// link state that described the host that went; a run cut off from its relay lost no
	// host it knows of, and goes on alone as such.
	if r.statRelayLost.Load() {
		return r.pal.net[severityFailing].with(" Relay lost "), true
	}
	if r.statHostLost.Load() {
		return r.pal.net[severityFailing].with(" Host lost "), true
	}
	switch state {
	case "down":
		return r.pal.net[severityFailing].with(" Net: down "), true
	case "connected":
	default:
		return r.pal.wait.with(" Net: wait "), true
	}

	// slow!     no whole world comes, or can, inside the guaranteed window;
	// desync n  this instance is n ticks out of step with the authority's epochs past
	//           what pacing trims: ahead, late crossings; behind, a growing lead;
	// loss n%   probes went unanswered often enough for the link to be the cause;
	// slow      the cadence backed off and prediction carries more.
	rtt := r.statRTT.Load()
	// Players rather than links: a guest holds one link whatever the session's size.
	players := r.gameCtx.World.Resources.Player
	// A spectator's feed has no round trip to read: the badge says whom it follows
	if r.gameCtx.World.Watches() {
		if players.Viewed() == 0 {
			return r.pal.net[severitySettled].with(fmt.Sprintf(" Spectating %dP ", players.Count())), true
		}
		return r.pal.net[severitySettled].with(fmt.Sprintf(" Spectating %X of %dP ", players.ViewSlot(), players.Count())), true
	}
	identity := fmt.Sprintf("%dP", players.Count())
	if slot := players.LocalSlot(); slot != parameter.NoPlayerSlot {
		identity += fmt.Sprintf(":%X", slot)
	}
	text := fmt.Sprintf(" %s %s", identity, status.FormatLatency(rtt))
	severity := latencySeverity(rtt)
	loss := r.statLoss.Load()
	switch {
	case r.statFloor.Load():
		text, severity = text+" slow! ", severityFailing
	case r.statStale.Load():
		late := r.statPaceLate.Load()
		text, severity = fmt.Sprintf("%s desync %d ", text, max(late, -late)), max(severity, severityDegrading)
	case loss >= parameter.StatusNetLossWarnPct:
		text, severity = fmt.Sprintf("%s loss %d%% ", text, loss), max(severity, severityDegrading)
	case r.statConstrained.Load() && r.statCadence.Load() != 0:
		text, severity = text+" slow ", max(severity, severityDegrading)
	default:
		text += " "
	}
	return r.pal.net[severity].with(text), true
}

// Link health as a player reads it, worst wins; latencySeverity is the round trip
// alone, which colors a badge that has nothing else to say.
const (
	severitySettled = iota
	severityDegrading
	severityFailing
)

func latencySeverity(ms int64) int {
	switch rtt := time.Duration(ms) * time.Millisecond; {
	case rtt >= parameter.StatusNetLatencyBad:
		return severityFailing
	case rtt >= parameter.StatusNetLatencyWarn:
		return severityDegrading
	}
	return severitySettled
}

// timeItem builds the time control indicator, present only when the game is paused
// until resumed, off real time, ticks at another rate than the default, or a step is pending
func (r *StatusBarRenderer) timeItem() (statusItem, bool) {
	if step := r.statStep.Load(); step > 0 {
		return r.pal.alarm.with(r.timeText.hold(step, "", "", func() string { return fmt.Sprintf(" STEP %d ", step) })), true
	}
	if r.gameCtx.TimeCtl.Holds(engine.HoldPause) {
		return r.pal.alarm.with(" PAUSED "), true
	}

	speed := r.statSpeed.Load()
	if brk := r.statBreak.Load(); brk != "" && brk != "-" {
		return r.pal.alarm.with(r.timeText.hold(-1, speed, brk, func() string { return fmt.Sprintf(" %sx>%s ", speed, brk) })), true
	}
	fast := speed != "" && speed != "1"
	tick := r.gameCtx.World.TickInterval()
	if !fast && tick == parameter.GameUpdateInterval {
		return statusItem{}, false
	}
	return r.pal.speed.with(r.timeText.hold(-2, speed, "", func() string {
		var b strings.Builder
		if fast {
			b.WriteString(" " + speed + "x")
		}
		if tick != parameter.GameUpdateInterval {
			fmt.Fprintf(&b, " %dHz", time.Second/tick)
		}
		return b.String() + " "
	})), true
}

// renderInputText draws runes from startX within maxWidth, scrolled to keep cursorPos,
// in [0, len(runes)], in view, and returns the cursor's column
func (r *StatusBarRenderer) renderInputText(buf *render.RenderBuffer, y, startX, maxWidth int, runes []rune, fg color.RGB, cursorPos int) int {
	if maxWidth <= 0 {
		return startX
	}

	textLen := len(runes)

	// No overflow: render all, return cursor screen position
	if textLen < maxWidth {
		for i, ch := range runes {
			buf.SetWithBg(startX+i, y, ch, fg, visual.RgbBackground)
		}
		return startX + cursorPos
	}

	// Overflow: compute scrolling window
	winStart, contentSlots, leftTrunc, rightTrunc := computeInputWindow(textLen, cursorPos, maxWidth)

	// Render indicators and content
	screenX := startX
	if leftTrunc {
		buf.SetWithBg(screenX, y, '<', visual.RgbTruncateIndicator, visual.RgbTruncateIndicatorBg)
		screenX++
	}
	winEnd := min(winStart+contentSlots, textLen)
	for i := winStart; i < winEnd; i++ {
		buf.SetWithBg(screenX, y, runes[i], fg, visual.RgbBackground)
		screenX++
	}
	if rightTrunc {
		buf.SetWithBg(screenX, y, '>', visual.RgbTruncateIndicator, visual.RgbTruncateIndicatorBg)
	}

	li := 0
	if leftTrunc {
		li = 1
	}
	return startX + li + (cursorPos - winStart)
}

// computeInputWindow determines the visible rune range for scrolled input text
// Returns window start index, content slot count, and truncation flags
func computeInputWindow(textLen, cursorPos, maxWidth int) (winStart, contentSlots int, leftTrunc, rightTrunc bool) {
	// Effective display length: cursor at end of text occupies one extra cell
	displayLen := textLen
	if cursorPos == textLen {
		displayLen++
	}

	// Initial placement: cursor at ~1/3 from left for typing comfort
	winStart = max(0, cursorPos-maxWidth/3)

	// Iterative fit: converge indicators and cursor visibility (max 2 passes)
	for range 3 {
		leftTrunc = winStart > 0
		li := 0
		if leftTrunc {
			li = 1
		}
		contentSlots = maxWidth - li
		winEnd := winStart + contentSlots

		rightTrunc = winEnd < displayLen
		if rightTrunc {
			contentSlots--
			winEnd = winStart + contentSlots
		}

		// Cursor must be in [winStart, winStart+contentSlots)
		if cursorPos < winStart {
			winStart = cursorPos
			continue
		}
		if cursorPos >= winStart+contentSlots {
			winStart = max(cursorPos-contentSlots+1, 0)
			continue
		}

		// Fill trailing slack: pull winStart back to maximize visible content
		visible := contentSlots
		if winStart+visible > displayLen {
			visible = displayLen - winStart
		}
		if visible < contentSlots && winStart > 0 {
			winStart -= min(contentSlots-visible, winStart)
			continue
		}

		break
	}

	return
}

// runesOf is text as runes in the bar's scratch, valid until the next call
func (r *StatusBarRenderer) runesOf(text string) []rune {
	r.runes = r.runes[:0]
	for _, ch := range text {
		r.runes = append(r.runes, ch)
	}
	return r.runes
}

// renderStatusMessage renders status message with right-truncation (shows start of
// text): runes are its cells from the from-th on, each in ink's color for its place
func (r *StatusBarRenderer) renderStatusMessage(buf *render.RenderBuffer, y, startX, maxWidth int, runes []rune, ink messageInk, from int) {
	if maxWidth <= 0 {
		return
	}

	textLen := len(runes)

	if textLen <= maxWidth {
		for i, ch := range runes {
			buf.SetWithBg(startX+i, y, ch, ink.at(from+i), visual.RgbBackground)
		}
		return
	}

	if maxWidth == 1 {
		buf.SetWithBg(startX, y, '>', visual.RgbTruncateIndicator, visual.RgbTruncateIndicatorBg)
		return
	}

	for i := range maxWidth - 1 {
		buf.SetWithBg(startX+i, y, runes[i], ink.at(from+i), visual.RgbBackground)
	}
	buf.SetWithBg(startX+maxWidth-1, y, '>', visual.RgbTruncateIndicator, visual.RgbTruncateIndicatorBg)
}
