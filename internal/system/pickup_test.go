package system

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// goldRig is two local cursors and a gold sequence under the systems that pick it
// up, ticked as the scheduler ticks them: every Update, then the settle
type goldRig struct {
	w         *engine.World
	gold      *GoldSystem
	pickup    *PickupSystem
	composite *CompositeSystem
	splash    *SplashSystem
	cursors   [2]core.Entity
	members   []core.Entity
	seen      []event.GameEvent // what the last tick's settle dispatched
}

func (r *goldRig) EventTypes() []event.EventType {
	return []event.EventType{event.EventGoldPickup, event.EventGoldCompleted, event.EventGoldDestroyed,
		event.EventSoundRequest, event.EventDroneRequest}
}

func (r *goldRig) HandleEvent(ev event.GameEvent) { r.seen = append(r.seen, ev) }

func newGoldRig(t *testing.T) *goldRig {
	t.Helper()
	w, first, second := testCursorWorld(t)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	r := &goldRig{w: w, cursors: [2]core.Entity{first, second},
		gold: ready(NewGoldSystem(w)).(*GoldSystem), pickup: ready(NewPickupSystem(w)).(*PickupSystem),
		composite: ready(NewCompositeSystem(w)).(*CompositeSystem), splash: ready(NewSplashSystem(w)).(*SplashSystem)}
	r.gold.HandleEvent(event.GameEvent{Type: event.EventGoldSpawnRequest})
	header, ok := w.Components.Header.GetPtr(r.gold.headerEntity)
	if !ok || len(header.MemberEntries) != parameter.GoldSequenceLength {
		t.Fatal("no gold sequence spawned")
	}
	for _, m := range header.MemberEntries {
		r.members = append(r.members, m.Entity)
	}
	settleWith(w, r.splash)
	return r
}

// stand puts a cursor on member i's cell, its shield up at radius or down at 0
func (r *goldRig) stand(cursor core.Entity, i int, radius float64) {
	pos, _ := r.w.Positions.GetPosition(r.members[i])
	r.w.Positions.SetPosition(cursor, pos)
	shield, _ := r.w.Components.Shield.GetPtr(cursor)
	shield.Active, shield.Radius = radius > 0, radius
}

// away takes a cursor off the sequence, its shield down
func (r *goldRig) away(cursor core.Entity) {
	r.w.Positions.SetPosition(cursor, component.PositionComponent{})
	shield, _ := r.w.Components.Shield.GetPtr(cursor)
	shield.Active = false
}

func (r *goldRig) tick() {
	r.seen = r.seen[:0]
	r.w.Resources.Game.State.IncrementGameTicks()
	r.composite.Update()
	r.pickup.Update()
	r.gold.Update()
	r.splash.Update()
	settleWith(r.w, r, r.composite, r.pickup, r.gold, r.splash)
}

// left is a member's pickup time left, -1 once it is gone
func (r *goldRig) left(i int) time.Duration {
	if g, ok := r.w.Components.Gold.GetPtr(r.members[i]); ok {
		return g.Left
	}
	return -1
}

func (r *goldRig) saw(et event.EventType) (n int) {
	for _, ev := range r.seen {
		if ev.Type == et {
			n++
		}
	}
	return n
}

// A map cleared under a sequence takes its header and members with no pass to
// breach it. The sequence ends destroyed all the same, once, and the request
// after lays a new one.
func TestAGoldSequenceClearedWithItsMapEndsDestroyed(t *testing.T) {
	r := newGoldRig(t)
	config := r.w.Resources.Config
	r.w.SetupMap(config.MapWidth, config.MapHeight, true, false, false)
	r.w.Resources.Event.Queue.Consume()
	if r.w.Components.Header.HasEntity(r.gold.headerEntity) {
		t.Fatal("the clear left the sequence's header")
	}
	r.tick()
	if n := r.saw(event.EventGoldDestroyed); n != 1 || r.gold.active {
		t.Fatalf("after the clear: %d destroyed, active %v, want one and the sequence over", n, r.gold.active)
	}
	r.tick()
	if n := r.saw(event.EventGoldDestroyed); n != 0 {
		t.Fatalf("the tick after: %d more destroyed", n)
	}
	r.gold.HandleEvent(event.GameEvent{Type: event.EventGoldSpawnRequest})
	if !r.gold.active || !r.w.Components.Header.HasEntity(r.gold.headerEntity) {
		t.Fatal("the request after laid no new sequence")
	}
}

// TestAShieldSplitsItsTimeAmongTheGoldItCovers: a bare cursor picks up the member
// it stands on in the pickup time; a shield over five takes five times as long and
// takes them together, and a member it does not cover keeps its time.
func TestAShieldSplitsItsTimeAmongTheGoldItCovers(t *testing.T) {
	r := newGoldRig(t)
	alone := int(parameter.GoldPickupTime / parameter.GameUpdateInterval)
	r.away(r.cursors[1])

	r.stand(r.cursors[0], 0, 0)
	for range alone - 1 {
		r.tick()
	}
	if got, want := r.left(0), parameter.GameUpdateInterval; got != want || r.left(1) != parameter.GoldPickupTime {
		t.Fatalf("a tick short of its time, the member under a bare cursor has %v left and its neighbor %v, want %v and all of it", got, r.left(1), want)
	}
	if r.tick(); r.left(0) != -1 {
		t.Fatalf("the member under a bare cursor has %v left after the pickup time", r.left(0))
	}

	r.stand(r.cursors[0], 5, 2) // members 3 to 7
	for range 5*alone - 1 {
		r.tick()
	}
	for i := 3; i <= 7; i++ {
		if got, want := r.left(i), parameter.GameUpdateInterval/5; got != want {
			t.Fatalf("a tick short of five glyphs' time, member %d has %v left, want %v", i, got, want)
		}
	}
	for _, ev := range r.seen {
		if p, ok := ev.Payload.(*event.GoldPickupPayload); ok && (len(p.Members) != 5 || p.Work != parameter.GameUpdateInterval/5) {
			t.Fatalf("over five members the cursor crosses %v for each of %d, want a fifth of its tick for each of five", p.Work, len(p.Members))
		}
	}
	r.tick()
	for i, want := range []time.Duration{-1, parameter.GoldPickupTime, parameter.GoldPickupTime, -1, -1, -1, -1, -1, parameter.GoldPickupTime, parameter.GoldPickupTime} {
		if got := r.left(i); got != want {
			t.Errorf("after five glyphs' time member %d has %v left, want %v", i, got, want)
		}
	}
	if !r.gold.active {
		t.Error("the sequence ended with four members standing")
	}
}

// TestEveryCursorThatWorkedOnGoldIsPaidItsCompletion: a sequence one cursor typed
// most of and another's shield worked on for a tick completes once for each, in
// slot order; two shields on one member add up; and the coin sounds at the gold,
// where a jump to it sounds nothing.
func TestEveryCursorThatWorkedOnGoldIsPaidItsCompletion(t *testing.T) {
	r := newGoldRig(t)
	r.away(r.cursors[0])
	r.away(r.cursors[1])

	r.gold.HandleEvent(event.GameEvent{Type: event.EventGoldJumpRequest, Payload: &event.GoldJumpRequestPayload{Entity: r.cursors[1]}})
	for _, ev := range r.w.Resources.Event.Queue.Consume() {
		if ev.Type == event.EventSoundRequest {
			t.Error("a jump to the gold sounds")
		}
	}

	for i := 1; i < len(r.members); i++ {
		r.w.PushEvent(event.EventCompositeMemberDestroyed, &event.CompositeMemberDestroyedPayload{
			HeaderEntity: r.gold.headerEntity, MemberEntity: r.members[i], Entity: r.cursors[1],
		})
	}
	r.tick()
	if !r.gold.active || r.left(0) != parameter.GoldPickupTime {
		t.Fatalf("nine members typed left the sequence active=%v with %v on its last", r.gold.active, r.left(0))
	}

	r.stand(r.cursors[0], 0, 0)
	r.stand(r.cursors[1], 0, 1)
	ticks := 0
	for r.gold.active && ticks < 100 {
		r.tick()
		ticks++
	}
	if want := int(parameter.GoldPickupTime/parameter.GameUpdateInterval) / 2; ticks != want {
		t.Fatalf("two cursors on one member picked it up in %d ticks, want %d", ticks, want)
	}
	var paid []core.Entity
	for _, ev := range r.seen {
		if p, ok := ev.Payload.(*event.GoldCompletionPayload); ok && ev.Type == event.EventGoldCompleted {
			paid = append(paid, p.Entity)
		}
	}
	if len(paid) != 2 || paid[0] != r.cursors[0] || paid[1] != r.cursors[1] {
		t.Errorf("the completion names %v, want each cursor that worked once, %v", paid, r.cursors)
	}
	coins := 0
	for _, ev := range r.seen {
		if p, ok := ev.Payload.(*event.SoundRequestPayload); ok && p.Name == parameter.SoundCoin && p.Placed {
			coins++
		}
	}
	if coins != 1 {
		t.Errorf("the completion sounded %d coins at the gold, want one", coins)
	}
}

// TestPickupLeavesOutAMemberItsWorkInFlightTakes: while a cursor's crossings wait
// out a lead, it stops working a member once what it has crossed takes the
// member's time, and works it again when a crossing went void.
func TestPickupLeavesOutAMemberItsWorkInFlightTakes(t *testing.T) {
	r := newGoldRig(t)
	r.away(r.cursors[1])
	r.stand(r.cursors[0], 0, 0)
	alone := int(parameter.GoldPickupTime / parameter.GameUpdateInterval)
	var flight []event.GameEvent
	work := func() bool {
		r.w.Resources.Game.State.IncrementGameTicks()
		r.pickup.Update()
		crossed := false
		for _, ev := range r.w.Resources.Event.Queue.Consume() {
			if ev.Type == event.EventGoldPickup {
				flight, crossed = append(flight, ev), true
			}
		}
		return crossed
	}
	for i := range alone {
		if !work() {
			t.Fatalf("tick %d of the pickup time crossed no work", i+1)
		}
	}
	if work() {
		t.Fatal("the cursor works a member its crossings in flight already take")
	}
	for _, ev := range flight[:alone-1] {
		r.gold.HandleEvent(ev)
		r.pickup.HandleEvent(ev)
	}
	if got := r.left(0); got != parameter.GameUpdateInterval || work() {
		t.Fatalf("with one crossing in flight the member has %v left and is worked again", got)
	}
	// the last crossing never lands: past the horizon the cursor makes up for it
	r.w.Resources.Game.State.SetGameTicks(r.w.Resources.Game.State.GetGameTicks() + parameter.NetworkApplyHorizonTicks + 1)
	if !work() {
		t.Fatal("past the apply horizon the cursor still counts on a crossing that went void")
	}
}

// TestGoldSoundsOnlyUnderTheCursorThisInstanceLooksFrom: a standing sequence is
// silent beside that cursor and under another's. Under it the hum and its twins are
// asked for at one level and one pitch, rising as the member's time runs out, and as
// it leaves both are let go, once.
func TestGoldSoundsOnlyUnderTheCursorThisInstanceLooksFrom(t *testing.T) {
	r := newGoldRig(t)
	drones := func() (hum, twins *event.DroneRequestPayload) {
		t.Helper()
		r.tick()
		for _, ev := range r.seen {
			if p, ok := ev.Payload.(*event.DroneRequestPayload); ok {
				switch {
				case p.Slot == parameter.DroneGoldHum && p.Name == parameter.SoundHum:
					hum = p
				case p.Slot == parameter.DroneGoldResonance && p.Name == parameter.SoundResonance:
					twins = p
				}
			}
		}
		return hum, twins
	}

	beside, _ := r.w.Positions.GetPosition(r.members[0])
	beside.Y ^= 1
	r.w.Positions.SetPosition(r.cursors[0], beside)
	r.stand(r.cursors[1], 5, 2)
	if hum, twins := drones(); hum != nil || twins != nil {
		t.Fatalf("a row off the gold, with another cursor on it, this one hears hum %+v and twins %+v", hum, twins)
	}

	r.away(r.cursors[1])
	r.stand(r.cursors[0], 0, 0)
	var rise float64
	for range 4 {
		hum, twins := drones()
		if hum == nil || twins == nil || hum.Level != parameter.GoldResonanceLevel || twins.Level != hum.Level || twins.Pitch != hum.Pitch || hum.Pitch < rise {
			t.Fatalf("over a member, the sequence asks for hum %+v and twins %+v, want both at %.2f and one pitch, no lower than %.2f", hum, twins, parameter.GoldResonanceLevel, rise)
		}
		rise = hum.Pitch
	}
	if math.Abs(rise-parameter.GoldResonanceRise*0.3) > 1e-9 {
		t.Errorf("three ticks into a member's ten the two stand %.3f semitones up, want %.3f", rise, parameter.GoldResonanceRise*0.3)
	}

	r.away(r.cursors[0])
	if hum, twins := drones(); hum == nil || twins == nil || hum.Level != 0 || twins.Level != 0 {
		t.Fatalf("its cursor gone, the pickup asks for hum %+v and twins %+v, want both let go", hum, twins)
	}
	if r.tick(); r.saw(event.EventDroneRequest) != 0 {
		t.Error("with no cursor on the gold the pickup keeps asking for drones")
	}
}

// TestTheCountdownFlashesWhileItsGoldIsPickedUp: the countdown is steady under another
// cursor's shield, flashes under the one this instance looks from and is steady again
// the tick it leaves. It flashes faster the less time all the members together have
// left, each tick's turn carried on from the last whatever its rate.
func TestTheCountdownFlashesWhileItsGoldIsPickedUp(t *testing.T) {
	r := newGoldRig(t)
	turn := visual.SplashTurns[component.SplashPickup]
	countdown := func() component.SplashComponent {
		t.Helper()
		r.tick()
		splashes := r.w.Components.Splash.Entities()
		if len(splashes) != 1 {
			t.Fatalf("%d countdowns stand by the sequence, want one", len(splashes))
		}
		c, _ := r.w.Components.Splash.GetComponent(splashes[0])
		return c
	}

	r.away(r.cursors[0])
	r.stand(r.cursors[1], 0, 0)
	if c := countdown(); c.Rate != 0 {
		t.Fatalf("under another cursor alone the countdown turns %.2f times a second", c.Rate)
	}

	r.away(r.cursors[1])
	r.stand(r.cursors[0], 1, 0)
	for range 6 {
		if c := countdown(); c.Rate < turn.Slow || c.Rate > turn.Slow+0.1 {
			t.Fatalf("over one member of ten the countdown turns %.2f times a second, want about %.2f with the rest to go", c.Rate, turn.Slow)
		}
	}
	r.away(r.cursors[0])
	if c := countdown(); c.Rate != 0 {
		t.Fatalf("its cursor gone, the countdown still turns %.2f times a second", c.Rate)
	}

	r.stand(r.cursors[0], 5, 20) // every member
	was := countdown()
	if was.Turned != 0 {
		t.Fatalf("back on the gold, the countdown starts %.2f turns in", was.Turned)
	}
	for {
		at := was.Turned + was.Rate*parameter.GameUpdateInterval.Seconds()
		c := countdown()
		if !r.gold.active {
			break
		}
		if d := c.Turned - at; math.Abs(d-math.Round(d)) > 1e-9 {
			t.Fatalf("the countdown jumps from %.3f turns to %.3f over a tick", at, c.Turned)
		}
		if c.Rate <= was.Rate {
			t.Fatalf("the countdown turns %.2f times a second after %.2f, want it faster as the gold runs out", c.Rate, was.Rate)
		}
		was = c
	}
	if was.Rate < turn.Fast-0.2 || was.Rate > turn.Fast {
		t.Errorf("with the gold about gone the countdown turned %.2f times a second, want near %.2f", was.Rate, turn.Fast)
	}
}
