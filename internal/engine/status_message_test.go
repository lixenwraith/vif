package engine

import (
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
)

func newMessageContext(t *testing.T) (*GameContext, *ManualClock) {
	t.Helper()
	clock := NewManualClock()
	return NewGameContextWithClock(NewWorld(), 80, 24, clock), clock
}

// TestAStatusMessageYieldsOnlyToItsRankOrItsMinimum: a message the one shown
// outranks is refused until that one has been up for its kind's minimum, one that
// ranks as high replaces it at once, and each leaves the bar after its kind's time.
func TestAStatusMessageYieldsOnlyToItsRankOrItsMinimum(t *testing.T) {
	ctx, clock := newMessageContext(t)

	ctx.SetStatusMessage("Host connection lost", parameter.StatusAlert)
	ctx.SetStatusMessage("Auto: on", parameter.StatusNotice)
	if got := ctx.GetStatusMessage(); got != "Host connection lost" {
		t.Fatalf("the bar reads %q inside the alert's minimum", got)
	}
	ctx.SetStatusMessage("Authority moved to participant 2", parameter.StatusAlert)
	if got := ctx.GetStatusMessage(); got != "Authority moved to participant 2" {
		t.Fatalf("the bar reads %q after an alert of the same rank", got)
	}

	clock.Step(parameter.StatusKinds[parameter.StatusAlert].Min)
	ctx.SetStatusMessage("TOWER DESTROYED", parameter.StatusNotice)
	if got := ctx.GetStatusMessage(); got != "TOWER DESTROYED" {
		t.Fatalf("the bar reads %q once the alert's minimum has passed", got)
	}
	shown := clock.Now().Add(parameter.StatusKinds[parameter.StatusNotice].Shown)
	if before, _, _ := ctx.ShownStatus(shown.UnixNano() - 1); before == "" {
		t.Fatal("the notice is gone before its kind's time")
	}
	if after, _, _ := ctx.ShownStatus(shown.UnixNano()); after != "" {
		t.Fatal("the notice outlives its kind's time")
	}
}

// TestAnAnnouncementHoldsTheLineForItsTime: nothing a run posts takes the line from
// its server's announcement while that shows, the console listing each all the same;
// the next announcement replaces it at once, a new game's clear leaves it and takes
// the goal, and its time over the line is any message's and a clear's again.
func TestAnAnnouncementHoldsTheLineForItsTime(t *testing.T) {
	ctx, clock := newMessageContext(t)
	const five, one = "This server closes in 5 minutes", "This server closes in 1 minute"
	shown := parameter.StatusKinds[parameter.StatusAnnounce].Shown

	ctx.SetStatusMessage(five, parameter.StatusAnnounce)
	clock.Step(shown - time.Nanosecond)
	for kind := parameter.StatusNotice; kind < parameter.StatusAnnounce; kind++ {
		ctx.SetStatusMessage("a run's "+parameter.StatusKindNames[kind], kind)
	}
	text, kind, age := ctx.ShownStatus(clock.Now().UnixNano())
	if text != five || kind != parameter.StatusAnnounce || age != shown-time.Nanosecond {
		t.Fatalf("at the end of an announcement's time the line reads %q as %s, up %v", text, parameter.StatusKindNames[kind], age)
	}
	lines, _ := ctx.ConsoleLines(nil)
	if n := int(parameter.StatusAnnounce) + 1; len(lines) != n || lines[0].Text != five || lines[n-1].Kind != parameter.StatusAlert {
		t.Fatalf("the console lists %+v, want the announcement and each message posted under it", lines)
	}

	ctx.SetStatusMessage(one, parameter.StatusAnnounce)
	ctx.SetStatusMessage("Reach the gate", parameter.StatusGoal)
	ctx.ClearStatusMessage()
	if got := ctx.GetStatusMessage(); got != one || ctx.StatusGoal() != "" {
		t.Fatalf("after a new game's clear the line reads %q over the goal %q", got, ctx.StatusGoal())
	}

	clock.Step(shown)
	ctx.ClearStatusMessage()
	if got := ctx.GetStatusMessage(); got != "" {
		t.Fatalf("a clear left %q, an announcement whose time was over", got)
	}
	ctx.SetStatusMessage(one, parameter.StatusAnnounce)
	clock.Step(shown)
	ctx.SetStatusMessage("Auto: on", parameter.StatusNotice)
	if got := ctx.GetStatusMessage(); got != "Auto: on" {
		t.Fatalf("the line reads %q once the announcement's time is over", got)
	}
}
