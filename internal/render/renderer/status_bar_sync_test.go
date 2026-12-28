package renderer

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

func newStatusBar(t *testing.T) (*StatusBarRenderer, *engine.ManualClock) {
	t.Helper()
	clock := engine.NewManualClock()
	gameCtx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, clock)
	gameCtx.World.Resources.Config.ColorMode = terminal.ColorModeTrueColor
	return NewStatusBarRenderer(gameCtx), clock
}

// seatPlayers fills the first n roster slots, which is what the badge counts.
func seatPlayers(r *StatusBarRenderer, n int) {
	w := r.gameCtx.World
	for slot := range n {
		w.Resources.Player.Bind(uint8(slot), w.CreateEntity(core.DomainShared))
	}
}

// TestASpectatorsBadgeNamesWhomItFollows: a spectator has no slot or round trip to
// read, so its badge says it spectates, from which player and among how many.
func TestASpectatorsBadgeNamesWhomItFollows(t *testing.T) {
	r, _ := newStatusBar(t)
	w := r.gameCtx.World
	w.Watch()
	r.statNet.Store("connected")
	if item, ok := r.networkBadge(); !ok || item.text != " Spectating 0P " {
		t.Fatalf("a spectator of nobody reads %#v, %t", item, ok)
	}
	seatPlayers(r, 3)
	w.Follow(2, 0)
	if item, ok := r.networkBadge(); !ok || item.text != " Spectating 2 of 3P " || item.bg != visual.RgbNetGoodBg {
		t.Fatalf("a spectator following slot 2 of three reads %#v, %t", item, ok)
	}
}

// TestStatusBarNetworkBadgeIsOneCellChosenBySeverity pins the collapse.
//
// One badge for the whole session: the round trip, colored by how well this
// instance is keeping up, and at most one qualifier, so a worse fact hides a
// lesser one rather than sitting beside it.
func TestStatusBarNetworkBadgeIsOneCellChosenBySeverity(t *testing.T) {
	r, _ := newStatusBar(t)

	if item, ok := r.networkBadge(); ok {
		t.Fatalf("a solo run renders %#v", item)
	}
	r.statNet.Store("idle")
	if item, ok := r.networkBadge(); ok {
		t.Fatalf("a run hosting where nobody can dial renders %#v", item)
	}

	r.statNet.Store("connected")
	r.gameCtx.World.AdoptSession(engine.SessionState{Live: true, SeatsOnly: true, Peers: 1})
	if item, ok := r.networkBadge(); ok {
		t.Fatalf("a run linked to its own bots alone renders %#v", item)
	}
	r.gameCtx.World.AdoptSession(engine.SessionState{Live: true, Peers: 2})

	r.statNet.Store("waiting")
	if item, ok := r.networkBadge(); !ok || item.text != " Net: wait " {
		t.Fatalf("waiting item = %#v, %t", item, ok)
	}

	// A link with no completed round trip yet has no reading to show. The count is
	// players, not links: a headless host's two guests read 2P:0 on every instance.
	r.statNet.Store("connected")
	seatPlayers(r, 2)
	if item, ok := r.networkBadge(); !ok || item.text != " 2P:0 -- " {
		t.Fatalf("unmeasured item = %#v, %t", item, ok)
	}

	r.statRTT.Store(42)
	if item, ok := r.networkBadge(); !ok || item.text != " 2P:0 42ms " || item.bg != visual.RgbNetGoodBg {
		t.Fatalf("converged item = %#v, %t", item, ok)
	}

	// A constrained link is the system working on a small link; the numbers behind
	// the word are in the status snapshot and in :session.
	r.statCadence.Store(8)
	r.statConstrained.Store(true)
	item, ok := r.networkBadge()
	if !ok || item.text != " 2P:0 42ms slow " || item.bg != visual.RgbNetWarnBg {
		t.Fatalf("constrained item = %#v, %t", item, ok)
	}

	// Loss outranks it: the link itself is dropping what the cadence plans around.
	r.statLoss.Store(7)
	if item, ok := r.networkBadge(); !ok || item.text != " 2P:0 42ms loss 7% " {
		t.Fatalf("lossy item = %#v, %t", item, ok)
	}

	// Being out of step outranks both: it says whether this participant's own
	// actions are still landing on time, which is the one a player can act on. The
	// number is how far, whichever way pacing read it.
	r.statStale.Store(true)
	r.statPaceLate.Store(-7)
	item, ok = r.networkBadge()
	if !ok || item.text != " 2P:0 42ms desync 7 " || item.bg != visual.RgbNetWarnBg {
		t.Fatalf("stale item = %#v, %t", item, ok)
	}

	// The floor outranks everything, and reads differently on purpose: not the
	// system degrading, the system unable to keep its guarantee. A guest, which
	// publishes on no cadence, reads its own breach the same.
	r.statFloor.Store(true)
	for _, cadence := range []int64{8, 0} {
		r.statCadence.Store(cadence)
		item, ok = r.networkBadge()
		if !ok || item.text != " 2P:0 42ms slow! " || item.bg != visual.RgbNetBadBg {
			t.Fatalf("floor item at a cadence of %d ticks = %#v, %t", cadence, item, ok)
		}
	}
}

// TestStatusBarBadgeColorsAnUnqualifiedLinkByItsRoundTrip is the reading the
// badge exists to give at a glance: a settled session with a slow link is not
// green, and nothing else on the bar says so.
func TestStatusBarBadgeColorsAnUnqualifiedLinkByItsRoundTrip(t *testing.T) {
	r, _ := newStatusBar(t)
	r.statNet.Store("connected")

	r.statRTT.Store(int64(parameter.StatusNetLatencyWarn / time.Millisecond))
	if item, _ := r.networkBadge(); item.bg != visual.RgbNetWarnBg {
		t.Fatalf("a %s link renders %#v", parameter.StatusNetLatencyWarn, item)
	}

	r.statRTT.Store(int64(parameter.StatusNetLatencyBad / time.Millisecond))
	if item, _ := r.networkBadge(); item.bg != visual.RgbNetBadBg {
		t.Fatalf("a %s link renders %#v", parameter.StatusNetLatencyBad, item)
	}
}

// TestStatusBarAuthorityLossHidesTheLinkItDescribed is the reading the severity
// order exists for: after the host has gone, a player count describes a session this
// instance is no longer in.
func TestStatusBarAuthorityLossHidesTheLinkItDescribed(t *testing.T) {
	r, _ := newStatusBar(t)
	r.statNet.Store("connected")
	r.statCadence.Store(4)
	r.statFloor.Store(true)

	r.statMigrating.Store(true)
	if item, ok := r.networkBadge(); !ok || item.text != " Migrating " || item.bg != visual.RgbNetWarnBg {
		t.Fatalf("migrating item = %#v, %t", item, ok)
	}

	// The loss that opened the succession stays behind it while the walk runs, with
	// the passes walked, and shows once the walk has given up.
	r.statHostLost.Store(true)
	r.statRejoin.Store(2)
	item, ok := r.networkBadge()
	if !ok || item.text != " Migrating 2 " || item.bg != visual.RgbNetWarnBg {
		t.Fatalf("walking item = %#v, %t", item, ok)
	}
	r.statMigrating.Store(false)
	r.statRejoin.Store(0)
	item, ok = r.networkBadge()
	if !ok || item.text != " Host lost " || item.bg != visual.RgbNetBadBg {
		t.Fatalf("host-loss item = %#v, %t", item, ok)
	}

	// A run cut off from its relay names the relay, whatever else it is linked to, and
	// goes on alone under that name.
	r.statRelayLost.Store(true)
	for _, fork := range []bool{true, false} {
		r.statHostLost.Store(fork)
		if item, ok = r.networkBadge(); !ok || item.text != " Relay lost " || item.bg != visual.RgbNetBadBg {
			t.Fatalf("relay-loss item, forked %t = %#v, %t", fork, item, ok)
		}
	}
	r.statRelayLost.Store(false)

	// And a link that has gone says so rather than reporting the peers it had.
	r.statNet.Store("down")
	item, ok = r.networkBadge()
	if !ok || item.text != " Net: down " || item.bg != visual.RgbNetBadBg {
		t.Fatalf("down item = %#v, %t", item, ok)
	}
}

// TestStatusBarNetworkCellHoldsItsWidth is why the cell is held at all: its inputs
// move on the correction cadence, and its width reflows every item beside it, so an
// unheld cell repaints faster than it can be read.
func TestStatusBarNetworkCellHoldsItsWidth(t *testing.T) {
	r, clock := newStatusBar(t)
	r.statNet.Store("connected")
	seatPlayers(r, 2)
	r.statRTT.Store(42)
	first, _ := r.networkItem()

	r.statStale.Store(true)
	r.statPaceLate.Store(7)
	if item, _ := r.networkItem(); item.text != first.text {
		t.Fatalf("the cell changed to %q inside its hold", item.text)
	}

	clock.Step(parameter.StatusNetworkHoldDuration)
	if item, _ := r.networkItem(); item.text != " 2P:0 42ms desync 7 " {
		t.Fatalf("the cell is %q after its hold, want the current reading", item.text)
	}
}

// statusContext is a 24-row screen whose status bar is its last two rows
func statusContext(width int) render.RenderContext {
	return render.RenderContext{ScreenWidth: width, ScreenHeight: 24, ViewportWidth: width,
		ViewportHeight: 24 - parameter.BottomMargin}
}

// statusRow renders the bar and reads one of its rows: its text and its backgrounds
func statusRow(r *StatusBarRenderer, rc render.RenderContext, y int) (string, []color.RGB) {
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, rc.ScreenWidth, rc.ScreenHeight)
	r.Render(rc, buf)
	var line strings.Builder
	bgs := make([]color.RGB, rc.ScreenWidth)
	for x := range rc.ScreenWidth {
		line.WriteRune(buf.CellAt(x, y).Rune)
		bgs[x] = buf.BackgroundAt(x, y, visual.RgbBackground)
	}
	return line.String(), bgs
}

// edges is where each run of one background starts
func edges(bgs []color.RGB) []int {
	var at []int
	for x := range bgs {
		if x == 0 || bgs[x] != bgs[x-1] {
			at = append(at, x)
		}
	}
	return at
}

// TestStatusBarKeysAndAMessageKeepTheirOwnCells is the split: the keys and a message
// share the bottom row, and the message starts where it always does whatever the
// keys say.
func TestStatusBarKeysAndAMessageKeepTheirOwnCells(t *testing.T) {
	r, _ := newStatusBar(t)
	msg := "host :777: ports below 1024 need root"
	r.gameCtx.SetStatusMessage(msg, parameter.StatusAlert)
	at := -1
	for _, keys := range []string{"", "2d", "d3fwx"} {
		r.gameCtx.SetLastCommand(keys)
		bar, _ := statusRow(r, statusContext(80), 23)
		i := strings.Index(bar, msg)
		switch {
		case i < 0 || !strings.Contains(bar[:max(i, 0)], keys):
			t.Fatalf("with keys %q the bar reads %q", keys, bar)
		case at >= 0 && i != at:
			t.Fatalf("the message moved from %d to %d with keys %q", at, i, keys)
		}
		at = i
	}
}

// TestStatusItemsSpanTheirRowByPriority: the items take the row above the line edge
// to edge, in priority order, a narrower screen dropping the lowest first, and their
// edges hold while a value grows by a digit.
func TestStatusItemsSpanTheirRowByPriority(t *testing.T) {
	r, _ := newStatusBar(t)
	r.statFPS.Store(9)
	wide, bgs := statusRow(r, statusContext(120), 22)
	energy, fps, tc := strings.Index(wide, "Energy"), strings.Index(wide, "FPS"), strings.LastIndex(wide, "TC")
	if energy < 0 || fps < energy || tc < fps {
		t.Fatalf("the items read %q", wide)
	}
	if i := slices.Index(bgs, visual.RgbBackground); i >= 0 {
		t.Fatalf("cell %d of %q is the bar's own background", i, wide)
	}
	r.statFPS.Store(10)
	if _, now := statusRow(r, statusContext(120), 22); !slices.Equal(edges(now), edges(bgs)) {
		t.Fatalf("the edges moved from %v to %v", edges(bgs), edges(now))
	}
	narrow, bgs := statusRow(r, statusContext(36), 22)
	if strings.Contains(narrow, "TC") || !strings.Contains(narrow, "Energy") || slices.Contains(bgs, visual.RgbBackground) {
		t.Fatalf("at 36 columns the items read %q", narrow)
	}
}

// TestALongMessageRisesOverTheItems: a message longer than its room on the bottom
// row starts on the items' row, broken after a slash, and ends on the bottom row,
// whole; under a keyboard, which hides the items' row, it stays on the bottom row.
func TestALongMessageRisesOverTheItems(t *testing.T) {
	r, _ := newStatusBar(t)
	msg := "Logging to /data/user/0/com.lixen.vif/files/state/vif/log/vif-log-261021-221500.jsonl"
	r.gameCtx.SetStatusMessage(msg, parameter.StatusNotice)
	rc := statusContext(63)
	items, _ := statusRow(r, rc, 22)
	line, _ := statusRow(r, rc, 23)
	head := strings.TrimRight(items, " ")
	if !strings.HasSuffix(head, "/") || !strings.HasPrefix(msg, head) ||
		!strings.HasSuffix(strings.TrimRight(line, " "), " "+msg[len(head):]) {
		t.Fatalf("the message reads %q over %q", items, line)
	}
	rc.StatusCovered = true
	if items, _ := statusRow(r, rc, 22); strings.Contains(items, "Logging") {
		t.Fatalf("under a keyboard the items' row reads %q", items)
	}
}

// TestConsoleStatusItemsReadOnTheirBackgrounds is the field that vanished: on a text console
// every item's text reads on its background, and only text-only items share the bar's black.
func TestConsoleStatusItemsReadOnTheirBackgrounds(t *testing.T) {
	t.Parallel()
	ubuntu := engine.ConsolePalette{BgColors: 8}
	for i, h := range [16]uint32{0x010101, 0xde382b, 0x39b54a, 0xffc706, 0x006fb8, 0x762671, 0x2cb5e9, 0xcccccc,
		0x808080, 0xff0000, 0x00ff00, 0xffff00, 0x0000ff, 0xff00ff, 0x00ffff, 0xffffff} {
		ubuntu.Colors[i] = color.RGB{R: uint8(h >> 16), G: uint8(h >> 8), B: uint8(h)}
	}
	var entries [16]uint8
	for i := range entries {
		entries[i] = uint8(i)
	}
	for name, p := range map[string]engine.ConsolePalette{"vga": render.VGAPalette, "ubuntu": ubuntu, "freebsd": render.FreeBSDPalette} {
		c := render.ConsoleFor(p)
		pal := statusPalette256(c)
		textOnly := append(pal.audio[:], pal.negative)
		for _, fg := range []color.RGB{pal.announce.text, pal.announce.mid, pal.announce.crest} {
			textOnly = append(textOnly, statusItem{fg: fg, bg: visual.RgbBackground})
		}
		items := append(append(append([]statusItem{pal.wait, pal.speed, pal.alarm, pal.energy, pal.boost,
			pal.apm, pal.gt, pal.fps, pal.label, pal.phase(0, 1)}, pal.mode[:]...), pal.net[:]...), pal.blink[:]...)
		for i, item := range append(items, textOnly...) {
			fg, bg := c.Nearest(item.fg, entries[:]...), c.NearestBackground(item.bg)
			if got := c.Contrast(fg, bg); got < 2.5 {
				t.Errorf("%s: item %d text %d on %d has contrast %.2f", name, i, fg, bg, got)
			}
			if i < len(items) && bg == visual.ConBlack {
				t.Errorf("%s: item %d takes the bar's own background", name, i)
			}
		}
	}
}

// TestStatusBarDownBadgeLeavesAfterItsDuration: a link that went down shows for
// StatusNetworkDownDuration and then leaves, a loss read once being noise beside a
// solo game; a link that comes back and goes down again starts its time over; and
// a lost host or relay or a succession stays while it lasts, the link's time running beneath.
func TestStatusBarDownBadgeLeavesAfterItsDuration(t *testing.T) {
	r, clock := newStatusBar(t)
	r.statNet.Store("down")
	if item, ok := r.networkItem(); !ok || item.text != " Net: down " {
		t.Fatalf("a link just down shows %q %v", item.text, ok)
	}
	clock.Step(parameter.StatusNetworkDownDuration - time.Millisecond)
	if _, ok := r.networkItem(); !ok {
		t.Fatal("the badge left before its duration")
	}
	clock.Step(time.Millisecond)
	if item, ok := r.networkItem(); ok {
		t.Fatalf("the badge %q stayed past its duration", item.text)
	}
	r.statNet.Store("connected")
	seatPlayers(r, 2)
	r.networkItem()
	r.statNet.Store("down")
	clock.Step(parameter.StatusNetworkHoldDuration)
	if item, ok := r.networkItem(); !ok || item.text != " Net: down " {
		t.Fatalf("a link down again shows %q %v", item.text, ok)
	}
	for _, cell := range []*atomic.Bool{r.statHostLost, r.statMigrating, r.statRelayLost} {
		cell.Store(true)
		clock.Step(parameter.StatusNetworkDownDuration + parameter.StatusNetworkHoldDuration)
		if item, ok := r.networkItem(); !ok || item.text == " Net: down " {
			t.Fatalf("a loss over a link down for good shows %q %v", item.text, ok)
		}
		cell.Store(false)
		if item, ok := r.networkItem(); ok {
			t.Fatalf("the down badge %q outlived its time beneath a loss", item.text)
		}
	}
}

// TestTheBadgeFlashesAtALostHost: a host lost reads on the badge in the failing and the
// degrading colors turn about for StatusFlashDuration, whatever became of the session
// meanwhile, since a run its server ended plays on alone at once; then the loss reads
// steady while it lasts and not at all once it is over. A link gone down flashes its
// own word the same way, a succession's badge outranks both, and a bar made after a
// loss shows none of it.
func TestTheBadgeFlashesAtALostHost(t *testing.T) {
	r, clock := newStatusBar(t)
	failing, degrading := r.pal.net[severityFailing], r.pal.net[severityDegrading]
	half := parameter.StatusFlashHalf
	flashes := func(text string) {
		t.Helper()
		for at := time.Duration(0); at < parameter.StatusFlashDuration; at += half {
			want := failing
			if at/half%2 == 1 {
				want = degrading
			}
			if item, ok := r.networkItem(); !ok || item != want.with(text) {
				t.Fatalf("%v after the loss the badge is %q on %v (%v), want %q on %v", at, item.text, item.bg, ok, text, want.bg)
			}
			clock.Step(half)
		}
	}

	r.statNet.Store("connected")
	seatPlayers(r, 2)
	r.networkItem()
	r.statHostLosses.Add(1)
	r.statHostLost.Store(true)
	flashes(" Host lost ")
	for range 3 {
		if item, ok := r.networkItem(); !ok || item != failing.with(" Host lost ") {
			t.Fatalf("past its flash a host still lost reads %q on %v (%v)", item.text, item.bg, ok)
		}
		clock.Step(half)
	}

	// Its server ended: the run was on its own before a frame was drawn
	r.statHostLost.Store(false)
	r.statNet.Store("off")
	r.statHostLosses.Add(1)
	flashes(" Host lost ")
	if item, ok := r.networkItem(); ok {
		t.Fatalf("its flash over, a run on its own shows the badge %q", item.text)
	}

	r.statNet.Store("down")
	flashes(" Net: down ")
	if item, ok := r.networkItem(); ok {
		t.Fatalf("its flash over, a link down shows the badge %q", item.text)
	}

	r.statNet.Store("connected")
	r.networkItem()
	r.statNet.Store("down")
	r.statRelayLost.Store(true)
	flashes(" Relay lost ")
	r.statRelayLost.Store(false)

	r.statNet.Store("connected")
	r.networkItem()
	r.statHostLosses.Add(1)
	r.statMigrating.Store(true)
	clock.Step(parameter.StatusNetworkHoldDuration) // past the reading the badge held
	if item, ok := r.networkItem(); !ok || item.text != " Migrating " {
		t.Fatalf("a succession under way reads %q (%v) over the loss that opened it", item.text, ok)
	}

	// A new game sets the count back, which is no loss
	r.statMigrating.Store(false)
	r.statNet.Store("off")
	clock.Step(parameter.StatusFlashDuration)
	r.networkItem()
	r.statHostLosses.Store(0)
	if item, ok := r.networkItem(); ok {
		t.Fatalf("a count set back reads as a loss: %q", item.text)
	}
	r.statHostLosses.Add(1)
	if item, ok := r.networkItem(); !ok || item.text != " Host lost " {
		t.Fatalf("the first loss after a count set back reads %q (%v)", item.text, ok)
	}

	later := NewStatusBarRenderer(r.gameCtx)
	later.statMigrating.Store(false)
	later.statNet.Store("off")
	if item, ok := later.networkItem(); ok {
		t.Fatalf("a bar made after a loss shows %q for it", item.text)
	}
}

// TestTheBarShowsAMessageThenThePromptThenTheGoal: a scenario's goal is held under
// every message and the press a held game waits on, so what the run reports shows
// over the prompt, and the goal returns once the game runs and a message has gone.
// The start screen, whose button asks, shows neither.
func TestTheBarShowsAMessageThenThePromptThenTheGoal(t *testing.T) {
	const ask, goal, joining = "Click or press a key to start", "Lesson 1 of 22: move onto the x", "Joining 127.0.0.1:7777..."
	r, clock := newStatusBar(t)
	held, running := statusContext(80), statusContext(80)
	held.Prompt = ask
	reads := func(rc render.RenderContext, want, when string) {
		t.Helper()
		if bar, _ := statusRow(r, rc, 23); !strings.Contains(bar, want) {
			t.Errorf("%s the bar reads %q, want %q", when, bar, want)
		}
	}
	r.gameCtx.SetStatusMessage(goal, parameter.StatusGoal)
	reads(held, ask, "with a goal under the start prompt")
	start := held
	start.StartScreen = true
	if bar, _ := statusRow(r, start, 23); strings.Contains(bar, ask) || strings.Contains(bar, goal) {
		t.Errorf("under the start screen the bar reads %q, want neither its button's prompt nor the goal", bar)
	}
	r.gameCtx.SetStatusMessage(joining, parameter.StatusProgress)
	reads(held, joining, "with a join under way")
	r.gameCtx.SetStatusMessage("Auto: on", parameter.StatusNotice)
	clock.Step(parameter.StatusKinds[parameter.StatusNotice].Shown)
	reads(running, goal, "a notice's time after the start")
}

// TestABandOfColorCrossesAnAnnouncement: a server's announcement reads on the line
// in its own color, and for its first StatusFlashDuration a band crosses it start to
// end in each StatusAnnounceSweepDuration: the crest at its middle, the mid halfway out,
// the text's color a reach away, the same either side. No message under its rank shows
// in its place, and the text is its own color alone once the band has crossed its times.
func TestABandOfColorCrossesAnAnnouncement(t *testing.T) {
	r, clock := newStatusBar(t)
	const word = "This server closes in 1 minute"
	band := r.pal.announce
	if band.text != visual.RgbStatusAnnounce || band.mid != visual.RgbStatusAnnounceMid || band.crest != visual.RgbStatusAnnounceCrest {
		t.Fatalf("an announcement's band is %+v", band)
	}
	rc := statusContext(80)
	r.gameCtx.SetStatusMessage("Host connection lost", parameter.StatusAlert)
	if line, inks := inksOf(t, r, rc, 23, "Host"); inks[0] != visual.RgbStatusMessageText {
		t.Fatalf("an alert reads %q in %v, an announcement's color", line, inks[0])
	}

	r.gameCtx.SetStatusMessage(word, parameter.StatusAnnounce)
	reach, pass := parameter.StatusAnnounceSweepReach, parameter.StatusAnnounceSweepDuration
	plain := func(when string) {
		t.Helper()
		r.gameCtx.SetStatusMessage("Auto: on", parameter.StatusNotice)
		line, inks := inksOf(t, r, rc, 23, word)
		for i, ink := range inks {
			if ink != band.text {
				t.Fatalf("%s cell %d of %q is %v, want the text's own %v", when, i, line, ink, band.text)
			}
		}
	}
	plain("as it is posted, the band a reach before its start,")

	// Half a crossing on, the band's middle stands on the middle of the band's way
	clock.Step(pass / 2)
	r.gameCtx.SetStatusMessage("Auto: on", parameter.StatusNotice)
	line, inks := inksOf(t, r, rc, 23, word)
	at := (len(word)+2*reach)/2 - reach
	for d := 0; d <= reach+1; d++ {
		before, after := inks[at-d], inks[at+d]
		want := band.at(float64(d) / float64(reach))
		if before != want || after != want {
			t.Fatalf("half a crossing on, %d from the band's middle %q reads %v and %v, want %v", d, line, before, after, want)
		}
	}
	if inks[at] != band.crest || inks[at-reach/2] != band.mid || inks[at-reach] != band.text || inks[at-1] == band.crest || inks[at-1] == band.mid {
		t.Fatalf("the band about cell %d of %q is %v", at, line, inks[at-reach:at+reach+1])
	}

	// A whole crossing, in steps a frame apart: one band, moving toward the end
	clock.Step(pass / 2)
	last, crossed := -1, make([]bool, len(word))
	for step := time.Duration(0); step < pass; step += pass / 50 {
		_, inks := inksOf(t, r, rc, 23, word)
		first, n := -1, 0
		for i, ink := range inks {
			if ink == band.text {
				continue
			}
			if crossed[i] = true; first < 0 {
				first = i
			}
			n++
		}
		if first >= 0 && (n > 2*reach || first < last || slices.Contains(inks[first:first+n], band.text)) {
			t.Fatalf("%v into a crossing the band is cells %d to %d after starting at %d: %v", step, first, first+n-1, last, inks)
		}
		last = max(last, first)
		clock.Step(pass / 50)
	}
	if i := slices.Index(crossed, false); i >= 0 {
		t.Fatalf("a crossing left cell %d of the announcement its own color throughout", i)
	}

	clock.Step(parameter.StatusFlashDuration - 2*pass)
	plain("its crossings over, where the next would start,")
	clock.Step(pass / 2)
	plain("half a crossing past its last")
}

// TestTheLinesCursorShowsTheCharacterUnderIt: within the line typed the cursor's
// block cuts out the character it stands on rather than hiding it; past the line's
// end it is the block alone.
func TestTheLinesCursorShowsTheCharacterUnderIt(t *testing.T) {
	r, clock := newStatusBar(t)
	for !cursorShown(r.gameCtx) {
		clock.Step(parameter.CursorBlinkDuration)
	}
	r.gameCtx.SetMode(core.ModeCommand)
	rc := statusContext(80)
	for _, c := range []struct {
		cursor int
		ch     rune
		fg, bg color.RGB
	}{{1, 'b', visual.RgbStatusCursorBg, visual.RgbCursor}, {3, parameter.CursorChar, visual.RgbCursor, visual.RgbStatusCursorBg}} {
		r.gameCtx.SetLine(engine.Line{Text: "abc", Cursor: c.cursor})
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, rc.ScreenWidth, rc.ScreenHeight)
		r.Render(rc, buf)
		row := ""
		for x := range rc.ScreenWidth {
			row += string(buf.CellAt(x, 23).Rune)
		}
		x := strings.Index(row, ":a") + 1 + c.cursor
		if cell := buf.CellAt(x, 23); x <= c.cursor || cell.Rune != c.ch || cell.Fg != c.fg || buf.BackgroundAt(x, 23, visual.RgbBackground) != c.bg {
			t.Fatalf("cursor at %d of %q: the line reads %q, its cell %q", c.cursor, "abc", row, cell.Rune)
		}
	}
}

// TestAnAnnouncementKeepsToTheBarWhateverTakesTheLine: a long announcement rises over
// the items, one band crossing both its rows; while the player types, which takes the
// line, it reads on the items' row, unless a keyboard hides that row; and its time
// over, it is gone.
func TestAnAnnouncementKeepsToTheBarWhateverTakesTheLine(t *testing.T) {
	r, clock := newStatusBar(t)
	const word = "This server closes in 1 minute"
	band, rc := r.pal.announce, statusContext(80)
	r.gameCtx.SetStatusMessage(word, parameter.StatusAnnounce)
	clock.Step(parameter.StatusFlashDuration)

	r.gameCtx.SetMode(core.ModeCommand)
	r.gameCtx.SetLine(engine.Line{Text: "session", Cursor: len("session")})
	items, inks := inksOf(t, r, rc, 22, word)
	if line, _ := inksOf(t, r, rc, 23, word); len(inks) == 0 || inks[0] != band.text || strings.Contains(line, word) || !strings.Contains(line, "ession") {
		t.Fatalf("while a command is typed the bar reads %q over %q", items, line)
	}
	covered := rc
	covered.StatusCovered = true
	if items, _ := inksOf(t, r, covered, 22, word); strings.Contains(items, word) {
		t.Fatalf("under a keyboard the items' row reads %q", items)
	}
	r.gameCtx.SetMode(core.ModeNormal)

	// Each cell of a long one, in reading order across its two rows, as one band crosses
	long := strings.TrimSpace(strings.Repeat("Servers are restarting. ", 4))
	r.gameCtx.SetStatusMessage(long, parameter.StatusAnnounce)
	narrow, pass := statusContext(63), parameter.StatusAnnounceSweepDuration
	head, _ := inksOf(t, r, narrow, 22, "Servers")
	head = strings.TrimRight(head, " ")
	if len(head) >= len(long) || long[len(head)] != ' ' {
		t.Fatalf("a long announcement rises as %q, want it broken after a space", head)
	}
	rest := long[len(head)+1:]
	crossed := make([]bool, len(long))
	crossed[len(head)] = true // the space it broke after shows no color
	for step := time.Duration(0); step < pass; step += pass / 100 {
		_, over := inksOf(t, r, narrow, 22, head)
		_, under := inksOf(t, r, narrow, 23, rest)
		if len(over) != len(head) || len(under) != len(rest) {
			t.Fatalf("a long announcement reads %d cells over %d, want %q over %q", len(over), len(under), head, rest)
		}
		first, end := -1, 0
		for i, ink := range append(append(over, band.text), under...) {
			if ink == band.text {
				continue
			}
			if crossed[i] = true; first < 0 {
				first = i
			}
			end = i + 1
		}
		if end-first > 2*parameter.StatusAnnounceSweepReach {
			t.Fatalf("%v into a crossing a long announcement shows color from cell %d to %d, more than one band", step, first, end-1)
		}
		clock.Step(pass / 100)
	}
	if i := slices.Index(crossed, false); i >= 0 {
		t.Fatalf("a crossing left cell %d of a long announcement its own color throughout", i)
	}

	clock.Step(parameter.StatusKinds[parameter.StatusAnnounce].Shown)
	if line, _ := inksOf(t, r, rc, 23, "Servers"); strings.Contains(line, "Servers") {
		t.Fatalf("its time over, the line reads %q", line)
	}
}

// TestAnAnnouncementsBandSuitsEachColorTier: in truecolor the band blends, each step
// out from its middle nearer the text's color and none of them a gray in xterm's cube,
// which an emulator in 256 colors shows it through; on a text console it is the three
// entries alone, crest, mid and text in turn.
func TestAnAnnouncementsBandSuitsEachColorTier(t *testing.T) {
	blend := statusPaletteTrueColor().announce
	far := func(a, b color.RGB) int { return color.RedmeanDistance(a, b) }
	prev, cube := blend.crest, []uint8{}
	for step := 1; step <= 16; step++ {
		c := blend.at(float64(step) / 16)
		if far(c, blend.text) > far(prev, blend.text) {
			t.Fatalf("%d sixteenths out the band is %v, farther from the text's color than %v before it", step, c, prev)
		}
		i := color.RGBTo256(c)
		if i < 16 || i > 231 {
			t.Fatalf("%d sixteenths out the band is %v, entry %d of 256: no color of the cube", step, c, i)
		}
		if len(cube) == 0 || cube[len(cube)-1] != i {
			cube = append(cube, i)
		}
		prev = c
	}
	if len(cube) < 6 {
		t.Fatalf("in 256 colors the band steps through %v, too few entries to read as a blend", cube)
	}

	stepped := statusPalette256(render.ConsoleFor(render.VGAPalette)).announce
	var seen []color.RGB
	for step := range 16 {
		c := stepped.at(float64(step) / 16)
		if c != stepped.crest && c != stepped.mid && c != stepped.text {
			t.Fatalf("%d sixteenths out a text console's band is %v, no entry of its three", step, c)
		}
		if len(seen) == 0 || seen[len(seen)-1] != c {
			seen = append(seen, c)
		}
	}
	if !slices.Equal(seen, []color.RGB{stepped.crest, stepped.mid, stepped.text}) || stepped.at(1) != stepped.text {
		t.Fatalf("a text console's band steps through %v, want its crest, mid and text", seen)
	}
}

// inksOf renders the bar and reads row y: its text, and the foreground of each cell
// of what, which stands on the bar's own background
func inksOf(t *testing.T, r *StatusBarRenderer, rc render.RenderContext, y int, what string) (string, []color.RGB) {
	t.Helper()
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, rc.ScreenWidth, rc.ScreenHeight)
	r.Render(rc, buf)
	var line strings.Builder
	for x := range rc.ScreenWidth {
		line.WriteRune(buf.CellAt(x, y).Rune)
	}
	x := strings.Index(line.String(), what)
	if x < 0 {
		return line.String(), nil
	}
	inks := make([]color.RGB, len(what))
	for i := range inks {
		if bg := buf.BackgroundAt(x+i, y, visual.RgbBackground); bg != visual.RgbBackground {
			t.Fatalf("cell %d of %q stands on %v, not the bar's background", i, what, bg)
		}
		inks[i] = buf.CellAt(x+i, y).Fg
	}
	return line.String(), inks
}
