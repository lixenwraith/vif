package engine

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// LocalControl is one instance's pre-install answer to "which shared cursors do I
// simulate", by slot, plus the slot input follows and its owner-authored state.
// None of it travels in a capture (D-13): control names the sender, the roster is
// re-derived from the cursor store, and the receiver writes the owner-authored set.
type LocalControl struct {
	control [parameter.MaxPlayers]component.ControlKind
	held    [parameter.MaxPlayers]bool
	local   uint8
	owned   []ownedCursorState
}

// ownedCursorState is one cursor's owner-authored set, read before a write
// replaces the stores. It is keyed by entity rather than by slot: a shared entity's
// identity is the one thing both instances agree on, and a slot can be reassigned
// by the same capture that carries the state.
type ownedCursorState struct {
	entity core.Entity
	energy owned[component.EnergyComponent]
	heat   owned[component.HeatComponent]
	shield owned[component.ShieldComponent]
	boost  owned[component.BoostComponent]
	weapon owned[component.WeaponComponent]
	combat owned[component.CombatComponent]
	view   owned[component.CursorViewComponent]
	ping   owned[component.PingComponent]
}

// owned is one component as this instance held it, absence included, so a restore
// never leaves behind a component the capture added and the owner does not hold.
type owned[T any] struct {
	value T
	held  bool
}

func readOwned[T any](s *Store[T], e core.Entity) owned[T] {
	v, ok := s.GetComponent(e)
	return owned[T]{value: v, held: ok}
}

func writeOwned[T any](s *Store[T], e core.Entity, o owned[T]) {
	if o.held {
		s.SetComponent(e, o.value)
		return
	}
	if s.HasEntity(e) {
		s.RemoveEntity(e)
	}
}

// CaptureCursorControl reads the assignment, and the owner-authored state of every
// cursor this instance authors, before the stores are replaced. Outside a session
// there is no second author to defer to, so nothing is held back.
// Caller MUST hold updateMutex.
func (w *World) CaptureCursorControl() LocalControl {
	var out LocalControl
	out.local = w.Resources.Player.LocalSlot()
	session := w.Session().Participant != 0
	w.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if int(c.Slot) < parameter.MaxPlayers {
			out.control[c.Slot], out.held[c.Slot] = c.Control, true
		}
		if session && c.Control != component.ControlRemote {
			out.owned = append(out.owned, w.readOwnedCursorState(e))
		}
		return true
	})
	return out
}

// Assignment is c without the owner-authored state it holds back, for a write of
// this instance's own world, whose cursor cells the capture already carries.
func (c LocalControl) Assignment() LocalControl {
	c.owned = nil
	return c
}

// readOwnedCursorState reads one cursor's owner-authored set.
// Caller MUST hold updateMutex.
func (w *World) readOwnedCursorState(e core.Entity) ownedCursorState {
	c := w.Components
	return ownedCursorState{
		entity: e,
		energy: readOwned(c.Energy, e),
		heat:   readOwned(c.Heat, e),
		shield: readOwned(c.Shield, e),
		boost:  readOwned(c.Boost, e),
		weapon: readOwned(c.Weapon, e),
		combat: readOwned(c.Combat, e),
		view:   readOwned(c.CursorView, e),
		ping:   readOwned(c.Ping, e),
	}
}

// restoreOwnedCursorState puts one cursor's owner-authored set back over what the
// capture wrote. Caller MUST hold updateMutex.
func (w *World) restoreOwnedCursorState(s ownedCursorState) {
	c := w.Components
	writeOwned(c.Energy, s.entity, s.energy)
	writeOwned(c.Heat, s.entity, s.heat)
	writeOwned(c.Shield, s.entity, s.shield)
	writeOwned(c.Boost, s.entity, s.boost)
	writeOwned(c.Weapon, s.entity, s.weapon)
	writeOwned(c.Combat, s.entity, s.combat)
	writeOwned(c.CursorView, s.entity, s.view)
	writeOwned(c.Ping, s.entity, s.ping)
}

// ownedCursorBit reports a store whose cells a cursor's owner authors, or its Wraith
// keeps of them: what WithoutLocalCursorState leaves out and restoreOwnedCursorState puts
// back, bar the Wraith's, which nobody drives.
func ownedCursorBit(bit ComponentBit) bool {
	switch bit {
	case EnergyBit, HeatBit, ShieldBit, BoostBit, WeaponBit, CombatBit, CursorViewBit, PingBit, WraithStatsBit:
		return true
	}
	return false
}

// WithoutLocalCursorState returns s without what RebindCursorRoster re-derives or
// restores: every cursor's control assignment, and the owner-authored cells of each
// one a participant owns, whose carrier is the sync stream. A correction that
// differs only there has moved no shared state; the manifest compares the same.
func (s SharedWorldState) WithoutLocalCursorState() SharedWorldState {
	authored := make(map[core.Entity]bool, len(s.Cursor))
	cursors := make([]StoreEntry[component.CursorComponent], len(s.Cursor))
	for i, en := range s.Cursor {
		if en.Value.PeerID != 0 {
			authored[en.Entity] = true
		}
		en.Value.Control = 0
		cursors[i] = en
	}
	s.Cursor = cursors
	s.Energy = dropOwned(s.Energy, authored)
	s.Heat = dropOwned(s.Heat, authored)
	s.Shield = dropOwned(s.Shield, authored)
	s.Boost = dropOwned(s.Boost, authored)
	s.Weapon = dropOwned(s.Weapon, authored)
	s.Combat = dropOwned(s.Combat, authored)
	s.CursorView = dropOwned(s.CursorView, authored)
	s.Ping = dropOwned(s.Ping, authored)
	s.WraithStats = dropOwned(s.WraithStats, authored)
	return s
}

func dropOwned[T any](rows []StoreEntry[T], authored map[core.Entity]bool) []StoreEntry[T] {
	out := make([]StoreEntry[T], 0, len(rows))
	for _, r := range rows {
		if !authored[r.Entity] {
			out = append(out, r)
		}
	}
	return out
}

// RebindCursorRoster rebuilds the roster from the installed cursor store in slot
// order and restores this instance's control (the handshake identity in a session,
// bar a Wraith or a cursor it supersedes, which nobody drives; none on a viewer; the
// held assignment outside one), input and view on its slot, and its cursors' owner-
// authored state; a joiner's new slot keeps the host's template. Caller MUST hold updateMutex.
func (w *World) RebindCursorRoster(prior LocalControl) {
	roster := w.Resources.Player
	slots := [parameter.MaxPlayers]core.Entity{}
	w.Components.Cursor.Each(func(e core.Entity, c *component.CursorComponent) bool {
		if int(c.Slot) < parameter.MaxPlayers && slots[c.Slot] == 0 {
			slots[c.Slot] = e
		}
		return true
	})

	session := w.Session()
	localID := session.Participant
	// The placements this instance has requested are still pending on the barrier
	// after the write; dropping them would snap the local cell back for a lead.
	// They are kept exactly when the same entity is still the cursor it drives.
	driven, queue := roster.Entity, roster.prediction
	// An install that brings a joiner its cursor fences off the arrival that would
	// have bound it, so the identity binds input as it binds control.
	local := prior.local
	watching := w.watches.Load()
	if watching {
		local = parameter.NoPlayerSlot
	}
	roster.Clear()
	for slot := range parameter.MaxPlayers {
		e := slots[slot]
		if e == 0 {
			continue
		}
		if !w.Components.Wraith.HasEntity(e) {
			w.Components.WraithStats.RemoveEntity(e) // left by a repair that took its Wraith back
		}
		if c, ok := w.Components.Cursor.GetPtr(e); ok {
			switch {
			case watching:
				c.Control = component.ControlRemote
			case localID != 0:
				c.Control = component.ControlRemote
				switch {
				case c.PeerID != localID || w.Components.Wraith.HasEntity(e):
				case session.Superseding:
					local = parameter.NoPlayerSlot // input follows no cursor meanwhile
				default:
					c.Control, local = component.ControlLocal, uint8(slot)
				}
			case prior.held[slot]:
				c.Control = prior.control[slot]
			}
		}
		roster.Bind(uint8(slot), e)
	}
	// Bind only re-points Entity for the slot that was local at the time, and the
	// roster was cleared, so the binding is restored explicitly afterwards.
	roster.SetLocal(local)
	if roster.Entity != 0 && roster.Entity == driven {
		roster.prediction = queue
	}
	if local != prior.local {
		w.FollowLocalCursor()
	}

	for _, held := range prior.owned {
		if w.SimulatesLocally(held.entity) {
			w.restoreOwnedCursorState(held)
		}
	}
}

// DisownCursors leaves this world driving no cursor: every cursor is remote and
// input follows none. A projection world predicts the shared domain for another
// instance and must simulate nothing that instance's own player systems own.
// Caller MUST hold updateMutex.
func (w *World) DisownCursors() {
	w.Components.Cursor.Each(func(_ core.Entity, c *component.CursorComponent) bool {
		c.Control = component.ControlRemote
		return true
	})
	w.Resources.Player.SetLocal(parameter.NoPlayerSlot)
}

// AdoptOwnedCursorState writes another instance's owner-authored cursor values
// over this world's, whoever this world thinks drives them. A projection reads the
// shield and energy the shared species react to as the instance it predicts for
// holds them, not as the authority's stale copy has them.
// Caller MUST hold updateMutex.
func (w *World) AdoptOwnedCursorState(prior LocalControl) {
	for _, held := range prior.owned {
		if w.Components.Cursor.HasEntity(held.entity) {
			w.restoreOwnedCursorState(held)
		}
	}
}
