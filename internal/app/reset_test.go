package app

import (
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
)

// halfReset settles a new game's request as a live run's loop does, under a lock it then
// frees: the world is cleared and the run counted on, and the rest is the scheduler's.
func halfReset(a *App, wait bool) {
	a.World().RunSafe(func() {
		a.World().Resources.Event.Queue.PushReady(event.GameEvent{Type: event.EventGameResetRequest,
			Payload: &event.GameResetPayload{Wait: wait}, Origin: event.OriginNetwork, Domain: core.DomainPlayer})
		a.scheduler.SettleLocked()
	})
}

// TestARoundMetByAResetIsTheNewGames: a host's round that falls as its reset stands between
// its halves describes the new game, which its guest installs while that game still waits
// for its first press.
func TestARoundMetByAResetIsTheNewGames(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA1A9, 2, [][2]int{{1, 2}})
	localCursors(t, apps)
	primeRetention(t, apps)
	host, guest := apps[0], apps[1]
	publish := func() {
		t.Helper()
		if err := host.corrections.PublishDue(); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	halfReset(host, true)
	publish()
	host.scheduler.RunTicks(0)
	halfReset(guest, true)
	guest.scheduler.RunTicks(0)
	applied := statOf(guest, "snapshot.corrections_applied")
	for range 4 {
		transportOf(t, guest).Drain(nil)
		guest.ApplyPendingCorrections()
		transportOf(t, host).Drain(nil)
		publish()
	}
	if !host.Context().TimeCtl.Holds(engine.HoldStart) || statOf(guest, "snapshot.corrections_applied") == applied {
		t.Fatalf("the waiting game's guest took none of its world, %d refused", statOf(guest, "snapshot.corrections_refused"))
	}
	if i, want, got, differs := snapshot.FirstDiff(host.SnapshotShared(), guest.SnapshotShared()); differs {
		t.Fatalf("the guest holds another world at line %d\n  host:  %s\n  guest: %s", i, want, got)
	}
}

// TestAJoinMetByAResetIsHandedTheNewGame: the world a join of a waiting game is handed is
// that game's own, its session's name and its cursors, though it was asked for as the
// host's reset stood between its halves; and one whose own reset stands so installs it.
func TestAJoinMetByAResetIsHandedTheNewGame(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA1A9, 2, [][2]int{{1, 2}})
	localCursors(t, apps)
	primeRetention(t, apps)
	host, guest := apps[0], apps[1]
	halfReset(host, true)
	body, tick, err := host.corrections.KeyframeAt(host.Position().Run, 0, time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("a join's world: %v", err)
	}
	host.scheduler.RunTicks(0)
	cap, err := snapshot.DecodeCapture(body)
	if err != nil {
		t.Fatal(err)
	}
	if want := mustCaptureShared(t, host); tick != 0 || cap.Header.Integrity != want.Header.Integrity {
		t.Fatalf("a join was handed tick %d of session %d with %d positions, the game stands at %d of %d with %d",
			tick, cap.Header.Session, len(cap.World.Positions), want.Header.Tick, want.Header.Session, len(want.World.Positions))
	}
	halfReset(guest, true)
	staged, err := guest.StageShared(cap)
	if err == nil {
		err = staged.Commit()
	}
	if err != nil {
		t.Fatalf("the new game's world was refused as the guest's own reset ran: %v", err)
	}
}

// TestADrainMetByAResetTakesTheNewGamesFirstEpoch: a guest's drain that falls as its own
// reset stands between its halves takes the epoch its host's new game opened with, which
// holds what the reset interrupted, and no later one says it again.
func TestADrainMetByAResetTakesTheNewGamesFirstEpoch(t *testing.T) {
	t.Parallel()
	apps := meshSession(t, 0xA1A9, 2, [][2]int{{1, 2}})
	local := localCursors(t, apps)
	primeRetention(t, apps)
	host, guest := apps[0], apps[1]
	halfReset(host, false)
	host.Tick(1)
	start := cursorPosition(host, local[0])
	host.Context().PushCrossing(event.EventCursorMoveRequest,
		&event.CursorMoveRequestPayload{Entity: local[0], X: start.X + 3, Y: start.Y})
	host.Settle()
	host.Tick(1)
	halfReset(guest, false)
	guest.membership.DrainOffTick()
	for range parameter.NetworkBarrierDelayTicks + 2 {
		tickAll(apps)
	}
	at := []int{cursorPosition(host, local[0]).X, cursorPosition(guest, local[0]).X}
	if !slices.Equal(at, []int{start.X + 3, start.X + 3}) {
		t.Fatalf("the host's cursor stands at %v on host and guest, want both where its new game's first epochs moved it, %d", at, start.X+3)
	}
}
