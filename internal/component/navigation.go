package component

import (
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vmath"
)

// NavigationComponent provides pathfinding state for kinetic entities
type NavigationComponent struct {
	// Snakes keep aim and routing on the same shared cursor between switches.
	LockedTarget core.Entity
	// LockTicks is how long since a snake head last weighed the cursors; the
	// spawn seeds it with the cooldown so a fresh head locks at once.
	LockTicks int

	// True when straight-line path to target is walkable
	HasDirectPath bool

	// Flow direction, valid when HasDirectPath is false
	FlowX float64
	FlowY float64

	// The body's footprint, set at spawn from its species': area line of sight and
	// the passability tier it steers by read it
	Footprint vmath.Footprint `in:"Width, Height: ..parameter.BehaviorFootprintMax"`

	// FlowLookahead is how far along the flow vector, in cells, the homing target is
	// placed while HasDirectPath is false
	FlowLookahead float64

	// UseRouteGraph enables per-route flow field navigation instead of shared optimal field
	// Default false: entity uses shared group flow field
	UseRouteGraph bool

	// RouteGraphID selects which pre-computed route graph to use (0 = none)
	// Set by spawning system when route graph is available for entity's gateway-target pair
	RouteGraphID uint32

	// RouteID selects which route's flow field to follow within the graph (-1 = unassigned, use shared field)
	RouteID int

	// Flee asks for a way from the cursors: a behavior's Flee raises it each tick it
	// runs, and the next tick's navigation answers it and lowers it, dropping the
	// goal of a body no longer asking. Roam asks alike for a way to anywhere far
	// off, answered in the Flee's fields.
	Flee, Roam bool
	// FleeGoalX, FleeGoalY are the cell a fleeing or roaming body heads for, kept
	// until the game tick FleeUntil, 0 while it has none
	FleeGoalX, FleeGoalY int
	FleeUntil            uint64
	// FleeX, FleeY are the point such a body steers at, on its way to the goal
	FleeX, FleeY float64
}
