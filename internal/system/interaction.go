package system

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// CursorOverlap describes one cursor's spatial contact with an entity.
type CursorOverlap struct {
	Cursor        core.Entity   // Cursor identifies the contacted player.
	OnCursor      bool          // OnCursor reports whether any part occupies the cursor cell.
	ShieldActive  bool          // ShieldActive reports whether the cursor shield is active.
	ShieldMembers []core.Entity // ShieldMembers lists parts the shield covers.
}

// CursorOverlaps holds every cursor contact in roster order.
type CursorOverlaps struct {
	Entries [parameter.MaxPlayers]CursorOverlap
	Count   int
}

// drawSpawnCells fills dst with placement candidates before any of them is
// examined. The filters that follow read live positions, and two instances hold a
// cursor a playout lead apart, so a draw count that depended on one would leave the
// shared stream at a different position on each — and every later spawn with it (D-8).
func drawSpawnCells(rng *vmath.FastRand, dst []vmath.Point, minX, rangeX, minY, rangeY int) {
	for i := range dst {
		dst[i] = vmath.Point{X: minX + rng.Intn(rangeX), Y: minY + rng.Intn(rangeY)}
	}
}

// halfMap is the radius in columns of the circle that half the map's longer side
// reaches, round on cells twice as tall as wide: a quasar zaps the cursor that
// leaves it, and a gold sequence hums as far
func halfMap(config *engine.ConfigResource) float64 {
	return float64(max(config.MapWidth/2, config.MapHeight))
}

// ClosestCursor returns the nearest rostered cursor in deterministic slot order.
func ClosestCursor(w *engine.World, fromX, fromY int) (core.Entity, int, int, bool) {
	var best core.Entity
	bestX, bestY, bestDist := 0, 0, -1
	for i := range parameter.MaxPlayers {
		e := w.Resources.Player.Slot(uint8(i))
		pos, ok := w.Positions.GetPosition(e)
		if !ok {
			continue
		}
		dx, dy := pos.X-fromX, pos.Y-fromY
		dist := dx*dx + dy*dy
		if bestDist < 0 || dist < bestDist {
			best = e
			bestX, bestY = pos.X, pos.Y
			bestDist = dist
		}
	}
	return best, bestX, bestY, best != 0
}

// CursorContactAt returns the cursor a shot entering a cell touches: an active
// shield containing the cell first, then an unshielded cursor on it, each in
// deterministic roster order. Zero when the cell touches none.
func CursorContactAt(w *engine.World, x, y int) core.Entity {
	for i := range parameter.MaxPlayers {
		cursor := w.Resources.Player.Slot(uint8(i))
		pos, ok := w.Positions.GetPosition(cursor)
		if !ok {
			continue
		}
		if shield, ok := w.Components.Shield.GetPtr(cursor); ok && shieldCovers(w, shield, pos.X, pos.Y, x, y) {
			return cursor
		}
	}
	for i := range parameter.MaxPlayers {
		cursor := w.Resources.Player.Slot(uint8(i))
		if pos, ok := w.Positions.GetPosition(cursor); ok && pos.X == x && pos.Y == y {
			return cursor
		}
	}
	return 0
}

// boostEffects is what a cursor's lit boosts do to it, on the instance that
// simulates it: a peer's copy is as old as its last sync
func boostEffects(w *engine.World, cursor core.Entity) component.BoostEffect {
	if b, ok := w.Components.Boost.GetPtr(cursor); ok {
		return b.Effects()
	}
	return 0
}

// damageScale is what a lit boost multiplies the damage of a cursor's hits of an
// attack family by, 1 for any other owner; the hit's artifact carries it (D-3)
func damageScale(w *engine.World, owner core.Entity, attack component.CombatAttackType) uint8 {
	if b, ok := w.Components.Boost.GetPtr(owner); ok {
		return b.DamageScale(attack)
	}
	return 1
}

// strikeCursor applies a hit or a species contact to one cursor: energy through an
// active shield, heat without one, nothing while a boost wards it. What neither pays
// is owed, the heat at the hit's drain (HeatSystem.addHeat). Only the cursor's owner
// applies it; every other instance saw the same shot and leaves the hit to that
// owner (D-2).
func strikeCursor(w *engine.World, cursor core.Entity, damage component.CursorDamage) {
	if !w.SimulatesLocally(cursor) || boostEffects(w, cursor)&component.BoostWards != 0 {
		return
	}
	if shield, ok := w.Components.Shield.GetPtr(cursor); ok && shield.Active {
		w.PushLocal(event.EventShieldDrainRequest, &event.ShieldDrainRequestPayload{
			Entity: cursor,
			Value:  damage.EnergyDrain,
		})
		return
	}
	w.PushLocal(event.EventHeatAddRequest, &event.HeatAddRequestPayload{
		Entity: cursor,
		Delta:  damage.HeatDelta,
		Drain:  damage.EnergyDrain,
	})
}

// strikeContacts strikes each cursor this instance simulates that an entity touches:
// a shield with members inside it, which also knocks them back, and a bare cursor
// on a member's cell unless the entity strikes shields alone.
func strikeContacts(w *engine.World, entity core.Entity, damage component.CursorDamage, bare bool) {
	overlaps := CheckCursorOverlaps(w, entity)
	for i := range overlaps.Count {
		o := &overlaps.Entries[i]
		if !w.SimulatesLocally(o.Cursor) {
			continue
		}
		if len(o.ShieldMembers) > 0 {
			w.PushCrossing(event.EventCombatAttackAreaCrossingRequest, &event.CombatAttackAreaRequestPayload{
				AttackType:   component.CombatAttackShield,
				OwnerEntity:  o.Cursor,
				OriginEntity: o.Cursor,
				TargetEntity: entity,
				HitEntities:  o.ShieldMembers,
			})
		} else if !bare || !o.OnCursor || o.ShieldActive {
			continue
		}
		strikeCursor(w, o.Cursor, damage)
	}
}

// strikeCursorsIn strikes every rostered cursor whose cell contains accepts, in roster order
func strikeCursorsIn(w *engine.World, contains func(x, y int) bool, damage component.CursorDamage) {
	for i := range parameter.MaxPlayers {
		cursor := w.Resources.Player.Slot(uint8(i))
		if pos, ok := w.Positions.GetPosition(cursor); ok && contains(pos.X, pos.Y) {
			strikeCursor(w, cursor, damage)
		}
	}
}

// CheckCursorOverlaps queries every cursor that touches an entity or its shield. The
// entity's cells are read once and each cursor tested against them, so a composite
// of m members costs m placement reads and not m for every roster slot.
func CheckCursorOverlaps(w *engine.World, entity core.Entity) CursorOverlaps {
	var result CursorOverlaps
	var buf [64]memberCell
	cells := buf[:0]
	if h, ok := w.Components.Header.GetPtr(entity); ok {
		for _, m := range h.MemberEntries {
			if m.Entity == 0 {
				continue
			}
			if pos, ok := w.Positions.GetPosition(m.Entity); ok {
				cells = append(cells, memberCell{entity: m.Entity, pos: pos})
			}
		}
	} else if pos, ok := w.Positions.GetPosition(entity); ok {
		cells = append(cells, memberCell{entity: entity, pos: pos})
	} else {
		return result
	}
	for i := range parameter.MaxPlayers {
		cursor := w.Resources.Player.Slot(uint8(i))
		if cursor == 0 {
			continue
		}
		overlap := overlapOf(w, cursor, cells)
		if !overlap.OnCursor && len(overlap.ShieldMembers) == 0 {
			continue
		}
		overlap.Cursor = cursor
		result.Entries[result.Count] = overlap
		result.Count++
	}
	return result
}

// memberCell is one cell an entity stands on: a member's, or a simple entity's own.
type memberCell struct {
	entity core.Entity
	pos    component.PositionComponent
}

// overlapOf evaluates one cursor against the cells an entity stands on.
func overlapOf(w *engine.World, cursor core.Entity, cells []memberCell) CursorOverlap {
	cursorPos, ok := w.Positions.GetPosition(cursor)
	if !ok {
		return CursorOverlap{}
	}
	shieldComp, shieldOK := w.Components.Shield.GetPtr(cursor)
	shieldActive := shieldOK && shieldComp.Active
	result := CursorOverlap{ShieldActive: shieldActive}
	for _, c := range cells {
		if c.pos == cursorPos {
			result.OnCursor = true
		}
		if shieldActive && shieldCovers(w, shieldComp, cursorPos.X, cursorPos.Y, c.pos.X, c.pos.Y) {
			result.ShieldMembers = append(result.ShieldMembers, c.entity)
		}
	}
	return result
}

// shieldCovers reports whether a shield centered on (cx, cy) reaches cell (x, y): up,
// with a reach, and the cell within its radius at the cell aspect
func shieldCovers(w *engine.World, shield *component.ShieldComponent, cx, cy, x, y int) bool {
	if !shield.Active || !(shield.Radius > 0) {
		return false
	}
	dyCirc := w.Resources.Config.CellAspect.Circular(float64(y - cy))
	return vmath.CircleContains(float64(x-cx), dyCirc, shield.Radius*shield.Radius)
}

// cursorCollects reports whether a cursor standing on (cx, cy) reaches cell (x, y)
// as a collector does: on it, or the cell within its ember or its shield. Both are
// owner-authored, so only the cursor's owner asks (D-13).
func cursorCollects(w *engine.World, cursor core.Entity, cx, cy, x, y int) bool {
	if cx == x && cy == y {
		return true
	}
	if heat, ok := w.Components.Heat.GetPtr(cursor); ok && heat.EmberActive {
		dyCirc := w.Resources.Config.CellAspect.Circular(float64(y - cy))
		if vmath.CircleContains(float64(x-cx), dyCirc, visual.EmberRadius*visual.EmberRadius) {
			return true
		}
	}
	shield, ok := w.Components.Shield.GetPtr(cursor)
	return ok && shieldCovers(w, shield, cx, cy, x, y)
}

// cursorDefeated is the owner-authored lifecycle predicate: energy and heat both
// at zero. Energy and heat each author half of it, and each pushes the crossing
// from its own file so the D-3 table sees both.
func cursorDefeated(w *engine.World, cursor core.Entity) bool {
	energy, energyOK := w.Components.Energy.GetComponent(cursor)
	heat, heatOK := w.Components.Heat.GetComponent(cursor)
	return energyOK && heatOK && energy.Current == 0 && heat.Current == 0
}
