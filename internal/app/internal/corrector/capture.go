package corrector

import (
	"errors"
	"fmt"
	"sort"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
)

// captureStatusLocked reads every shared-surface registry cell through
// snapshot.SharedKey, the predicate the compared surface uses, so a capture carries
// exactly what a session is asserted to agree on. Keys are reselected only after a
// registration: SharedKey over every key would be most of a capture's cost.
// Caller MUST hold updateMutex.
func (c *Corrector) captureStatusLocked() snapshot.StatusState {
	if c.sharedStatus.gen != c.world.Resources.Status.Gen() {
		c.sharedStatus = StatusKeysLocked(c.world, snapshot.SharedKey)
	}
	return StatusCellsLocked(c.world, c.sharedStatus)
}

// StatusKeys is a selection of the registry's keys by kind, in key order so two
// instances holding equal state produce equal bytes, made at registration count gen.
type StatusKeys struct {
	gen                          uint64
	ints, bools, floats, strings []string
}

// StatusKeysLocked selects the registry keys keep admits. Caller MUST hold updateMutex.
func StatusKeysLocked(w *engine.World, keep func(string) bool) StatusKeys {
	reg := w.Resources.Status
	gen := reg.Gen() // before the keys, so a registration between reads as stale
	return StatusKeys{gen: gen, ints: keysWhere(reg.Ints.Keys(), keep), bools: keysWhere(reg.Bools.Keys(), keep),
		floats: keysWhere(reg.Floats.Keys(), keep), strings: keysWhere(reg.Strings.Keys(), keep)}
}

func keysWhere(keys []string, keep func(string) bool) []string {
	var out []string
	for _, k := range keys {
		if keep(k) {
			out = append(out, k)
		}
	}
	return out
}

// StatusCellsLocked reads the registry cells k names. Caller MUST hold updateMutex.
func StatusCellsLocked(w *engine.World, k StatusKeys) snapshot.StatusState {
	reg := w.Resources.Status
	return snapshot.StatusState{
		Ints: cellsOf(k.ints, func(k string) snapshot.IntCell {
			return snapshot.IntCell{Key: k, Value: reg.Ints.Get(k).Load()}
		}),
		Bools: cellsOf(k.bools, func(k string) snapshot.BoolCell {
			return snapshot.BoolCell{Key: k, Value: reg.Bools.Get(k).Load()}
		}),
		Floats: cellsOf(k.floats, func(k string) snapshot.FloatCell {
			return snapshot.FloatCell{Key: k, Value: reg.Floats.Get(k).Get()}
		}),
		Strings: cellsOf(k.strings, func(k string) snapshot.StringCell {
			return snapshot.StringCell{Key: k, Value: reg.Strings.Get(k).Load()}
		}),
	}
}

// cellsOf is one registry kind's cells. It is nil for no keys rather than empty,
// because the encoding distinguishes the two and the capture's integrity hash covers it.
func cellsOf[C any](keys []string, cell func(string) C) []C {
	var out []C
	for _, k := range keys {
		out = append(out, cell(k))
	}
	return out
}

// InstallStatusLocked writes the captured surface back. An unknown key is skipped
// rather than refused: the registry is frozen after construction, and a metric
// added between builds is a telemetry difference rather than a simulation one.
// Caller MUST hold updateMutex.
func InstallStatusLocked(w *engine.World, state snapshot.StatusState) {
	reg := w.Resources.Status
	for _, c := range state.Ints {
		if reg.Ints.Has(c.Key) {
			reg.Ints.Get(c.Key).Store(c.Value)
		}
	}
	for _, c := range state.Bools {
		if reg.Bools.Has(c.Key) {
			reg.Bools.Get(c.Key).Store(c.Value)
		}
	}
	for _, c := range state.Floats {
		if reg.Floats.Has(c.Key) {
			reg.Floats.Get(c.Key).Set(c.Value)
		}
	}
	for _, c := range state.Strings {
		if reg.Strings.Has(c.Key) {
			reg.Strings.Get(c.Key).Store(c.Value)
		}
	}
}

// CaptureShared reads the shared world at the current tick. The whole capture is
// taken inside one critical section: one assembled across two ticks would describe
// a world that never existed.
func (c *Corrector) CaptureShared() (snapshot.SharedCapture, error) {
	return c.CaptureSharedWith(nil)
}

// CaptureSharedWith is CaptureShared with beside run in the capture's own critical
// section, for what must be read at the tick the capture describes.
func (c *Corrector) CaptureSharedWith(beside func()) (snapshot.SharedCapture, error) {
	var (
		cap snapshot.SharedCapture
		err error
	)
	c.world.RunSafe(func() {
		if cap, err = c.CaptureSharedLocked(); err == nil && beside != nil {
			beside()
		}
	})
	if err != nil {
		return snapshot.SharedCapture{}, err
	}
	if err := c.sealCapture(&cap); err != nil {
		return snapshot.SharedCapture{}, err
	}
	return cap, nil
}

// CaptureSharedLocked is the read without its seal, for a comparison under the lock.
// The header's tick and crossing fences are read with the body, so nothing applied
// between them can fall outside what the header says the body contains.
// Caller MUST hold updateMutex.
func (c *Corrector) CaptureSharedLocked() (snapshot.SharedCapture, error) {
	cap, err := c.CaptureLightLocked()
	if err == nil {
		cap.World = c.world.CaptureSharedWorld()
	}
	return cap, err
}

// CaptureLightLocked is a capture without its store rows: what an index built in
// place needs beside the rows it reads where they stand. Caller MUST hold updateMutex.
func (c *Corrector) CaptureLightLocked() (snapshot.SharedCapture, error) {
	var (
		cap snapshot.SharedCapture
		err error
	)
	cap.World.NextEntity, cap.World.Created, cap.World.Destroyed = c.world.SharedAllocator()
	cap.Streams = c.world.Resources.Rand.SaveStreams(core.DomainShared)
	cap.FSM = c.scheduler.ExportFSM()
	cap.Status = c.captureStatusLocked()
	cap.Systems, err = CaptureSystemStatesLocked(c.world)
	if err != nil {
		return snapshot.SharedCapture{}, err
	}
	for _, sys := range c.world.Systems() {
		if fences, ok := sys.(interface {
			AppliedCrossingFences() link.CrossingFences
		}); ok {
			cap.Header.Crossings = fences.AppliedCrossingFences()
			break
		}
	}
	st := c.run.Position()
	reg := c.world.Resources.Status
	cfg := c.world.Resources.Config
	term, holder := c.run.AuthorityStamp()
	clock := c.run.Clock()
	crossings := cap.Header.Crossings
	cap.Header = snapshot.CaptureHeader{
		Term:           term,
		Authority:      holder,
		Schema:         snapshot.Schema,
		JournalSchema:  uint64(event.JournalSchema),
		Run:            st.Run,
		Tick:           st.Tick,
		TickInterval:   c.world.TickInterval(),
		Seed:           c.world.Resources.Rand.Root(),
		Session:        c.world.Resources.Rand.Session(),
		ScenarioID:     c.scenario.Name,
		ScenarioDigest: c.scenario.Digest(),
		ContentID:      reg.Strings.Get("content.source").Load(),
		ContentFiles:   uint64(reg.Ints.Get("content.files").Load()),
		ContentBlocks:  uint64(reg.Ints.Get("content.blocks").Load()),
		ContentLines:   uint64(reg.Ints.Get("content.lines").Load()),
		MapWidth:       cfg.MapWidth,
		MapHeight:      cfg.MapHeight,
		Crossings:      crossings,
		Held:           clock.Held() && !clock.Holds(engine.HoldFreeze), // which each run takes and ends for itself
		Start:          clock.Holds(engine.HoldStart),
		Rate:           engine.ScaleStep(clock.Scale(), 0), // real time for one off the ladder, which no crossing sets
	}
	return cap, nil
}

// sealCapture pins the corpus and hashes the capture, outside the world lock.
func (c *Corrector) sealCapture(cap *snapshot.SharedCapture) error {
	cap.Header.ContentPin = c.content.Pin()
	return c.encoder.Seal(cap)
}

// CaptureSystemStatesLocked collects every declared carrier's state, in system
// name order so two instances holding equal state produce equal bytes.
//
// Caller MUST hold updateMutex.
func CaptureSystemStatesLocked(w *engine.World) ([]snapshot.SystemStateRecord, error) {
	type carrier struct {
		name  string
		saver engine.SharedStateSaver
	}
	carriers := make([]carrier, 0, 8)
	for _, sys := range w.Systems() {
		saver, ok := sys.(engine.SharedStateSaver)
		if !ok {
			continue
		}
		if manifest.SnapshotFor(sys.Name()) != engine.SnapshotState {
			// The boundary suite fails this pair at build time; refusing here as
			// well keeps a capture from silently carrying undeclared state if the
			// suite is ever skipped.
			return nil, fmt.Errorf("system %q saves shared state without declaring it", sys.Name())
		}
		carriers = append(carriers, carrier{name: sys.Name(), saver: saver})
	}
	sort.Slice(carriers, func(i, j int) bool { return carriers[i].name < carriers[j].name })

	out := make([]snapshot.SystemStateRecord, 0, len(carriers))
	for _, c := range carriers {
		data, err := c.saver.SaveShared()
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", c.name, err)
		}
		out = append(out, snapshot.SystemStateRecord{System: c.name, Data: data})
	}
	return out, nil
}

// InstallShared replaces this instance's shared world with a capture: identity,
// then integrity, then every carrier's offer, and only then is anything written. A
// half-installed world is a divergence that looks like a working session. This is
// the direct form; a running instance takes StageShared instead.
func (c *Corrector) InstallShared(cap snapshot.SharedCapture) error {
	if err := c.VerifyCapture(cap); err != nil {
		return err
	}
	if err := c.installShared(cap, true); err != nil {
		return err
	}
	c.world.RunSafe(func() { c.confirmPredictionsLocked(cap.Header.Tick) })
	return nil
}

// confirmPredictionsLocked settles the prediction ledger against this world, which is the
// authority's at tick. Caller MUST hold updateMutex.
func (c *Corrector) confirmPredictionsLocked(tick uint64) {
	c.world.ConfirmPredictedDeaths(tick, c.world)()
}

// installShared writes a capture whose identity has already been established, by
// replacing the shared world wholesale.
func (c *Corrector) installShared(cap snapshot.SharedCapture, reconcileLocal bool) error {
	_, err := c.writeShared(cap, false, reconcileLocal)
	return err
}

// ReconcileShared writes a capture by moving the live world onto it rather than
// replacing it, and reports how far apart the two were. The difference is read
// inside the same critical section as the write: it is a statement about one
// instant, and a tick later it would describe a correction already applied.
func (c *Corrector) ReconcileShared(cap snapshot.SharedCapture) (engine.WorldDifference, error) {
	return c.writeShared(cap, true, true)
}

// writeShared is WriteSharedLocked under the world lock, reconciling against the
// world as it is read there or replacing it wholesale.
func (c *Corrector) writeShared(cap snapshot.SharedCapture, reconcile, reconcileLocal bool) (engine.WorldDifference, error) {
	var (
		err  error
		diff engine.WorldDifference
	)
	c.world.RunSafe(func() {
		var held *snapshot.SharedCapture
		if reconcile {
			var cur snapshot.SharedCapture
			if cur, err = c.CaptureSharedLocked(); err != nil {
				return
			}
			held = &cur
		}
		diff, _, err = c.WriteSharedLocked(cap, held, reconcileLocal, false)
	})
	return diff, err
}

// WriteSharedLocked is the one install. With held, the live world as read under this
// lock, it moves the stores onto cap and reports how far they stood from it, and a
// world already equal to cap takes clock and barrier alone, as a hash-only answer
// does; without held it replaces them. own marks a world this instance wrote itself,
// a journal's opening, whose cursor cells are its own already and none held back. settled
// is the own placements in flight that went with it (adoptSnapshotBarrierLocked).
func (c *Corrector) WriteSharedLocked(cap snapshot.SharedCapture, held *snapshot.SharedCapture, reconcileLocal, own bool) (diff engine.WorldDifference, settled uint64, err error) {
	if held != nil {
		diff = engine.SharedWorldDifference(held.World.WithoutLocalCursorState(), cap.World.WithoutLocalCursorState())
		if diff.Entries == 0 && snapshot.HoldsBesideWorld(*held, cap) {
			c.adoptClockLocked(cap.Header)
			return diff, c.adoptSnapshotBarrierLocked(cap.Header), nil
		}
	}
	func() {
		// Dry run first: a carrier that rejects its record must do so before the
		// stores are touched. Only the live carrier can refuse because of state the
		// live world holds, which a staging pass never has.
		savers := SharedStateSaversLocked(c.world)
		for _, rec := range cap.Systems {
			saver, ok := savers[rec.System]
			if !ok {
				err = fmt.Errorf("capture names system %q, which this build does not run", rec.System)
				return
			}
			if checker, ok := saver.(engine.SharedStateChecker); ok {
				if e := checker.CheckShared(rec.Data); e != nil {
					err = fmt.Errorf("refuse %s: %w", rec.System, e)
					return
				}
			}
		}

		// The roster and every cursor's control assignment are re-derived from this
		// instance's own position after the stores are written, not adopted (D-13).
		local := c.world.CaptureCursorControl()
		if own {
			local = local.Assignment()
		}
		if held != nil {
			c.world.ReconcileSharedWorld(cap.World)
		} else {
			c.world.InstallSharedWorld(cap.World)
		}
		c.world.RebindCursorRoster(local)
		c.adoptClockLocked(cap.Header)

		if unknown := c.world.Resources.Rand.LoadStreams(core.DomainShared, cap.Streams); len(unknown) > 0 {
			err = fmt.Errorf("capture names RNG streams this build does not issue: %v", unknown)
			return
		}
		for _, rec := range cap.Systems {
			if e := savers[rec.System].LoadShared(rec.Data); e != nil {
				err = fmt.Errorf("install %s: %w", rec.System, e)
				return
			}
		}
		if e := c.scheduler.ImportFSM(cap.FSM, reconcileLocal); e != nil {
			err = e
			return
		}

		// The barrier is rebased with the world. Tick classifies barrier-bound
		// artifacts; each source's fence classifies its ordinary stream.
		settled = c.adoptSnapshotBarrierLocked(cap.Header)

		// Last, so a carrier that publishes on load does not overwrite the
		// captured surface with a value derived from this instance's own history.
		InstallStatusLocked(c.world, cap.Status)
	}()
	return diff, settled, err
}

// adoptClockLocked moves the simulation clock, the event queue's record position and
// what the scheduler publishes from the tick alone to the header's tick; a crossing
// stamped from a stale position would be scheduled into a past the barrier refuses.
// Anything derived from more than the tick is recomputed by the next tick.
func (c *Corrector) adoptClockLocked(h snapshot.CaptureHeader) {
	c.world.Resources.Game.State.SetGameTicks(h.Tick)
	c.world.Resources.Event.Queue.RebaseStamp(h.Run, h.Tick)
	c.log.SetRun(h.Run)
	c.log.SetTick(h.Tick)
	reg := c.world.Resources.Status
	reg.Ints.Get("engine.ticks").Store(int64(h.Tick))
	reg.Ints.Get("time.game_elapsed_ms").Store(
		engine.SimTime(h.Tick, h.TickInterval).Sub(engine.SimEpoch).Milliseconds())
	c.world.Resources.Time.Update(
		engine.SimTime(h.Tick, h.TickInterval),
		c.world.Resources.Time.RealTime,
		h.TickInterval)
}

// adoptSnapshotBarrierLocked tells the crossing barrier which capture its world now
// holds: the tick it was read at, the boundary for barrier-bound artifacts, and each
// source's applied crossing fence. It reports the own placements in flight the barrier
// settled with it: that world held them, or a roster change it is past dropped them. Caller
// MUST hold updateMutex.
func (c *Corrector) adoptSnapshotBarrierLocked(header snapshot.CaptureHeader) (settled uint64) {
	for _, sys := range c.world.Systems() {
		if b, ok := sys.(interface {
			AdoptSnapshot(uint64, uint32, link.CrossingFences) uint64
		}); ok {
			settled += b.AdoptSnapshot(header.Tick, header.Authority, header.Crossings)
		}
	}
	return settled
}

// SharedStateSaversLocked indexes this world's declared carriers by name.
// Caller MUST hold updateMutex.
func SharedStateSaversLocked(w *engine.World) map[string]engine.SharedStateSaver {
	out := make(map[string]engine.SharedStateSaver, 8)
	for _, sys := range w.Systems() {
		if saver, ok := sys.(engine.SharedStateSaver); ok {
			out[sys.Name()] = saver
		}
	}
	return out
}

// VerifyCaptureIdentity answers "is this header describing my session" without
// requiring the body a full verification hashes.
func (c *Corrector) VerifyCaptureIdentity(h snapshot.CaptureHeader) error {
	if h.Schema != snapshot.Schema {
		return fmt.Errorf("capture schema %d, this build reads %d", h.Schema, snapshot.Schema)
	}
	return c.anchorMismatch("manifest", h)
}

// anchorMismatch holds h to the session this instance is in, read under the lock: between
// a reset's halves the run is the new game's and the session the last one's. Caller MUST
// NOT hold updateMutex.
func (c *Corrector) anchorMismatch(what string, h snapshot.CaptureHeader) (err error) {
	c.world.RunSafe(func() { err = FirstAnchorMismatch(what, c.run.SessionAnchorFields(snapshot.Anchor(h))) })
	return err
}

// VerifyCapture reports whether this instance can install a capture: whether it is
// intact, and whether it describes the same session by SessionAnchorFields, the set
// the join handshake uses, so the two cannot disagree about one peer. The corpus is
// provenance, not a condition: a shared capture carries no player-domain glyphs.
func (c *Corrector) VerifyCapture(cap snapshot.SharedCapture) error {
	if cap.Header.Schema != snapshot.Schema {
		return fmt.Errorf("capture schema %d, this build reads %d",
			cap.Header.Schema, snapshot.Schema)
	}
	if !c.encoder.Verify(cap) {
		return errors.New("capture integrity hash does not match its body")
	}

	return c.anchorMismatch("capture", cap.Header)
}
