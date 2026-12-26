package component

import (
	"time"

	"github.com/lixenwraith/vif/internal/core"
)

// TrailCapacity is ring buffer size for trail particles
const TrailCapacity = 24

// MissileTrailPoint stores position snapshot for trail rendering
type MissileTrailPoint struct {
	X, Y float64       `in:"CellMin..CellMax"` // Sub-cell precise position
	Age  time.Duration // Time since creation
}

// MissileComponent holds missile entity state (pure data)
type MissileComponent struct {
	Owner core.Entity // Owner cursor, or the Shared host of a mounted launcher

	// Hostile marks a mounted launcher's missile: it homes on cursors and Damage is what
	// its blast costs each cursor inside it
	Hostile bool
	Damage  CursorDamage

	// Target assignment
	TargetEntity core.Entity // Header for composite, entity for single
	HitEntity    core.Entity // Specific member to hit (same as Target for non-composite)

	// Flight time, counted on the deadline timer that ends it, at the last trail emission
	LastTrailEmit time.Duration

	// Trail ring buffer
	Trail     [TrailCapacity]MissileTrailPoint
	TrailHead int `in:"0..TrailCapacity-1"` // Next write index
	TrailLen  int `in:"0..TrailCapacity"`   // Current valid entries
}
