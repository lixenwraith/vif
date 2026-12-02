package app

import (
	"errors"
	"fmt"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
)

// RunServer wires, runs and tears down a dedicated host.
func RunServer(cfg Config) error {
	cfg.Mode = ModeServer
	a, err := newSessionApp(runConfig{Config: cfg})
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			core.HandleCrash(r) // does not return under unix
		}
		a.Close()
	}()
	return a.Serve()
}

// Serve holds the session open until a signal or its lifetime policy ends it. It is
// App.Loop with the presentation removed and the frame handshake kept: the scheduler
// applies render backpressure at real time and slower, so a run that never released
// it would tick at the timeout rather than at the interval.
func (a *App) Serve() error {
	if a.cfg.Mode != ModeServer {
		return fmt.Errorf("%s mode is not a dedicated host", a.cfg.Mode)
	}
	sigChan, stopSignals := notifySignals()
	defer stopSignals()

	if err := a.hub.StartAll(); err != nil {
		return err
	}
	// Before the lobby, not after it. The lobby is a wait, and a wait is exactly
	// when a supervisor most needs an answer: a probe that only appears once the
	// session is running would report nothing for the whole window in which the
	// pod is starting, which reads as a pod that failed to start.
	if err := a.startProbe(); err != nil {
		// Refused rather than degraded. A probe that did not bind is a pod whose
		// orchestrator cannot tell a healthy host from a wedged one, which is a
		// worse condition than a host that did not start.
		return err
	}
	// After the probe, so a supervisor can already see the run, and before the
	// lobby, because the window an allocated session gives its first guest is the
	// lobby. An unbounded policy starts too and simply never reaches a deadline.
	a.life.Start(time.Now())
	// Before the lobby, which the host's own bots may be all of.
	if err := a.membership.SeatBots(); err != nil {
		return err
	}

	if err := a.membership.StartHostSession(sigChan); err != nil {
		switch {
		case errors.Is(err, membership.ErrSessionCanceled):
			return nil
		case errors.Is(err, membership.ErrSessionExpired):
			a.logSessionEnd(a.life.State(time.Now()))
			return nil
		}
		return err
	}
	a.membership.ActivateNetworkSession()
	// Paused during construction so the lobby wait does not age a game-time
	// deadline; the start gate is what releases tick zero.
	a.ctx.TimeCtl.SetPaused(false)

	a.frameReady <- struct{}{}
	a.scheduler.Start()
	// After the scheduler, not before it. From here a dial is a mid-run join rather
	// than a lobby member, so a dropped guest comes back into the slot its departure
	// released. The gate reads a capture a playout lead ahead, so arming it over a
	// stopped clock would time every such dial out.
	a.membership.OpenMidRunJoins()
	a.log.Info("session", "msg", "server running",
		"address", a.cfg.Membership.HostAddress, "capacity", a.membership.SessionCapacity())

	frameTicker := time.NewTicker(a.ctx.FrameInterval())
	defer frameTicker.Stop()
	report := time.NewTicker(parameter.ServeReportInterval)
	defer report.Stop()
	life := time.NewTicker(parameter.LifecycleInterval)
	defer life.Stop()
	var lastSummary string

	for {
		select {
		case sig := <-sigChan:
			// A signal drains rather than exits: the roster is what the session is
			// for, and a rollout that ended a match in progress would be a rollout
			// nobody could schedule. A second signal ends it, and so does a drain
			// that finds an empty roster or runs out its deadline. The host's own
			// bots are nobody's match, so they leave at once.
			a.membership.HaltSeats(false)
			st := a.interrupt(time.Now(), "signal "+sig.String())
			a.log.Info("app", "msg", "signal received",
				"signal", sig.String(), "phase", st.Phase.String(),
				"guests", st.Guests, "reason", st.Reason)
			if st.Expired {
				a.logSessionEnd(st)
				return nil
			}
			a.membership.Announce("This server is closing in " + a.life.Policy().Drain.String())

		case <-frameTicker.C:
			a.releaseFrame()

		case now := <-life.C:
			st := a.observeLife(now)
			if st.Expired {
				a.logSessionEnd(st)
				return nil
			}
			a.holdVacant(st)

		case <-report.C:
			lastSummary = a.reportSession(lastSummary)
		}
	}
}

// reportSession logs the session's summary where it differs from last, and returns
// it: a parked session reads the same line until somebody arrives.
func (a *App) reportSession(last string) string {
	if summary := a.membership.LoggedSummary(); summary != last {
		a.log.Info("session", "msg", "session summary", "summary", summary)
		return summary
	}
	return last
}

// observeLife folds the guests here into the lifetime policy: a place that waits for
// its player is nobody here, so the grace counts from the last departure, beside
// that place's wait, and a drain waits for no Wraith. A guest that came and went
// between two readings left a place too, which ends the first-guest window.
func (a *App) observeLife(now time.Time) lifecycle.State {
	present := a.membership.GuestsPresent()
	if present == 0 && a.membership.GuestCount() > 0 && a.life.State(now).Phase == lifecycle.PhaseWaiting {
		a.life.Observe(1, now)
	}
	return a.life.Observe(present, now)
}

// interrupt folds the roster in at the instant of the signal and only then asks the
// policy what a termination request means: the loop's last observation can be a whole
// parameter.LifecycleInterval old, and a stale empty roster would end a session
// somebody had only just joined.
func (a *App) interrupt(now time.Time, reason string) lifecycle.State {
	a.observeLife(now)
	return a.life.Interrupt(now, reason)
}

// holdVacant parks a session nobody is in. An unbounded host resets an abandoned
// world once; a host with -empty preserves it until that grace ends the process, so
// a reconnect inside the grace returns to the same match.
func (a *App) holdVacant(st lifecycle.State) {
	if st.Phase != lifecycle.PhaseVacant {
		// The vacancy is over, so the restart it spent is spent. Cleared here and not
		// on the resume: a dial that never becomes a participant leaves the phase
		// vacant, and a restart it re-armed would fire on the next reading.
		a.vacantReset.Store(false)
		a.resumeVacant()
		return
	}
	// A place that waits keeps the world running: its wait is game time.
	if a.membership.GuestCount() > 0 {
		return
	}
	if a.ctx.TimeCtl.SetPaused(true) {
		a.parked.Store(true)
		if a.life.Policy().Empty > 0 {
			a.log.Info("session", "msg", "session parked", "tick", a.Position().Tick,
				"expires_in", st.Remaining.Round(time.Second).String())
		} else {
			a.log.Info("session", "msg", "session parked", "tick", a.Position().Tick,
				"restart_in", parameter.SessionVacantReset.String())
		}
	}
	a.dropOwnerlessCursors()
	if a.life.Policy().Empty > 0 {
		return
	}
	if st.Vacant < parameter.SessionVacantReset || !a.vacantReset.CompareAndSwap(false, true) {
		return
	}
	a.log.Info("session", "msg", "parked session restarted",
		"vacant", st.Vacant.Round(time.Second).String(), "tick", a.Position().Tick)
	a.world.RunSafe(func() {
		a.world.PushEventFull(event.EventGameResetRequest, &event.GameResetPayload{},
			event.OriginSession, core.DomainShared)
	})
}

// dropOwnerlessCursors is the roster half of an empty session: a dedicated host
// drives no cursor, so with no guest every cursor on the map belongs to nobody. It
// exists for the restart above, whose boot spawns the cursor a solo run starts with
// — which a mid-run join cannot take, because an arrival creates a cursor in a free
// slot and would find this one occupied.
func (a *App) dropOwnerlessCursors() {
	var held int
	a.world.RunSafe(func() { held = a.world.Resources.Player.Count() })
	if held == 0 {
		return
	}
	a.world.RunSafe(func() {
		a.world.PushEventFull(event.EventCursorDespawnRequest,
			&event.CursorDespawnRequestPayload{All: true}, event.OriginSession, core.DomainShared)
	})
	a.log.Info("session", "msg", "parked session dropped ownerless cursors", "cursors", held)
}

// resumeVacant releases a parked session. It is called from the accept goroutine
// before the mid-run gate reads a capture a playout lead ahead of the current tick:
// that gate waits on ticks, so a dial served by a stopped clock would time out
// instead of being admitted. A run that never parked is untouched.
func (a *App) resumeVacant() {
	if !a.parked.CompareAndSwap(true, false) {
		return
	}
	a.ctx.TimeCtl.SetPaused(false)
	a.log.Info("session", "msg", "parked session resumed", "tick", a.Position().Tick)
}

// logSessionEnd records why an allocated session stopped. It is the one line an
// operator reading a pod's last output needs: a container that exits cleanly says
// nothing about whether it was never claimed, emptied, or asked to go.
func (a *App) logSessionEnd(st lifecycle.State) {
	a.log.Info("session", "msg", "session ended",
		"phase", st.Phase.String(), "reason", st.Reason, "guests", st.Guests,
		"address", a.cfg.Membership.HostAddress, "tick", a.Position().Tick)
}

// releaseFrame is App.frame's handshake without the frame: it takes the completed
// update and lets the next tick start.
func (a *App) releaseFrame() {
	select {
	case <-a.gameUpdateDone:
	default:
		return // an update is still running; the tick that finishes it releases itself
	}
	select {
	case a.frameReady <- struct{}{}:
	default: // channel full, skip signal
	}
}
