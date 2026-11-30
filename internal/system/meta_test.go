package system

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A scenario's ask for a play mode waits on the context for the router, which alone
// moves a live run's mode; an ask for any other mode is none, and so is one a replay
// makes, whose recording journals the change itself.
func TestMetaLeavesAPlayModeAskForTheRouter(t *testing.T) {
	w := engine.NewWorld()
	ctx := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	meta := ready(NewMetaSystem(ctx)).(*MetaSystem)
	ask := func(m core.GameMode) {
		meta.HandleEvent(event.GameEvent{Type: event.EventModeRequest, Payload: &event.ModeChangedPayload{Mode: m}})
	}
	ask(core.ModeInsert)
	if m, ok := ctx.TakeModeAsk(); !ok || m != core.ModeInsert {
		t.Fatalf("an ask for Insert left %v (%v), want Insert", m, ok)
	}
	if _, ok := ctx.TakeModeAsk(); ok {
		t.Fatal("a taken ask was there to take again")
	}
	ask(core.ModeSearch)
	ask(core.ModeCommand)
	if m, ok := ctx.TakeModeAsk(); ok {
		t.Fatalf("asks for a search and the command line left %v, want none", m)
	}
	w.FollowJournal()
	if ask(core.ModeNormal); ctx.GetMode() != core.ModeNormal {
		t.Fatalf("a replay's ask moved the mode to %v", ctx.GetMode())
	}
	if _, ok := ctx.TakeModeAsk(); ok {
		t.Fatal("a replay kept an ask its recording answers")
	}
}

// TestOnlyAServerAnnounces: the line a session's server says is posted as an
// announcement, and a scenario's message that names that kind as an alert, which
// takes no line from the server's word.
func TestOnlyAServerAnnounces(t *testing.T) {
	w := engine.NewWorld()
	clock := engine.NewManualClock()
	ctx := engine.NewGameContextWithClock(w, 40, 24, clock)
	meta := ready(NewMetaSystem(ctx)).(*MetaSystem)
	const word, wave = "This server closes in 1 minute", "WAVE 10"

	meta.HandleEvent(event.GameEvent{Type: event.EventSessionAnnounce, Payload: &event.SessionAnnouncePayload{Text: word}})
	meta.HandleEvent(event.GameEvent{Type: event.EventMetaStatusMessageRequest,
		Payload: &event.MetaStatusMessagePayload{Message: wave, Kind: parameter.StatusAnnounce}})
	if text, kind, _ := ctx.ShownStatus(clock.Now().UnixNano()); text != word || kind != parameter.StatusAnnounce {
		t.Fatalf("the line reads %q as %s, want the server's word", text, parameter.StatusKindNames[kind])
	}
	lines, _ := ctx.ConsoleLines(nil)
	if len(lines) != 2 || lines[1].Text != wave || lines[1].Kind != parameter.StatusAlert {
		t.Fatalf("the console lists %+v, want the scenario's message as an alert", lines)
	}
}

// An endless run's cycle doublings hold at DamageMultiplierMax, past the 63 an
// int64 holds, and a capture naming more installs the cap.
func TestTheDamageMultiplierHoldsAtItsCap(t *testing.T) {
	w := engine.NewWorld()
	meta := ready(NewMetaSystem(engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock()))).(*MetaSystem)
	stat := w.Resources.Status.Ints.Get("energy.damage_multiplier")
	for range 64 {
		meta.HandleEvent(event.GameEvent{Type: event.EventCycleDamageMultiplierIncrease})
	}
	if got := stat.Load(); got != parameter.DamageMultiplierMax {
		t.Fatalf("64 doublings read x%d, want the cap x%d", got, parameter.DamageMultiplierMax)
	}
	data, _ := json.Marshal(metaSnapshot{DamageMultiplier: math.MaxInt64})
	if err := meta.LoadShared(data); err != nil {
		t.Fatal(err)
	}
	if got := stat.Load(); got != parameter.DamageMultiplierMax {
		t.Fatalf("a capture naming x%d installed x%d, want the cap x%d", int64(math.MaxInt64), got, parameter.DamageMultiplierMax)
	}
}
