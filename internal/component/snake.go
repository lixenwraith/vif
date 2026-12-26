package component

import (
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vmath"
)

// Snake trail buffer sizing
const (
	SnakeTrailCapacity = 128 // Ring buffer size for position history
)

// SnakeComponent marks the root snake controller entity (container header)
type SnakeComponent struct {
	HeadEntity core.Entity
	BodyEntity core.Entity

	// Spawn state
	SpawnOriginX, SpawnOriginY int  `in:"CellMin..CellMax"`
	SpawnRemaining             int  // Segments left to spawn
	SpawnTickCounter           int  // Ticks since last segment spawn
	SpawnComplete              bool // True when initial spawn finished or interrupted

	// Shield state (head immunity while body alive)
	IsShielded bool
}

// SnakeHeadComponent holds head-specific state, attached to head header entity
type SnakeHeadComponent struct {
	// Movement trail (ring buffer of segment center positions)
	Trail     [SnakeTrailCapacity]vmath.Point `in:"X, Y: CellMin..CellMax"`
	TrailHead int                             `in:"0..SnakeTrailCapacity-1"` // Next write index
	TrailLen  int                             // Current valid entries

	// Facing direction for perpendicular member placement
	FacingX, FacingY float64 `in:"-2..2"`

	// Growth queue (pending segments from glyph consumption)
	GrowthPending int

	// Last recorded position for trail delta calculation
	LastTrailX, LastTrailY int
}

// SnakeSegment represents a 3-cell wide body segment (metadata only)
// Member entity resolution via HeaderComponent.MemberEntries + SnakeMemberComponent
type SnakeSegment struct {
	// Rest position from trail
	RestX, RestY float64 `in:"CellMin..CellMax"`

	// Connectivity state
	Connected bool
}

// SnakeBodyComponent holds body-specific state, attached to body header entity
type SnakeBodyComponent struct {
	Segments []SnakeSegment // Ordered head→tail
}

// DetachSnapshot returns a copy whose segments share no storage with this one;
// SnakeSystem writes rest positions in place. See HeaderComponent.DetachSnapshot.
func (b SnakeBodyComponent) DetachSnapshot() SnakeBodyComponent {
	b.Segments = append([]SnakeSegment(nil), b.Segments...)
	return b
}

// SnakeMemberComponent provides segment and lateral info for each body member
type SnakeMemberComponent struct {
	SegmentIndex  int `in:"0.."` // Which segment (0 = closest to head)
	LateralOffset int // -1, 0, +1 perpendicular to direction
	MaxHitPoints  int // Initial HP for health ratio calculation
}
