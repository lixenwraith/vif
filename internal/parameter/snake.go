package parameter

// Snake head dimensions (5×3, appears square in terminal)
const (
	SnakeHeadWidth         = 5
	SnakeHeadHeight        = 3
	SnakeHeadHeaderOffsetX = 2 // Center of 5-wide
	SnakeHeadHeaderOffsetY = 1 // Center of 3-tall
)

// Snake trail and segment configuration
const (
	SnakeMaxSegments = 20

	// SnakeSegmentSpacing: distance between segment centers in cells
	// Configurable for testing; lower = tighter body
	SnakeSegmentSpacing = 1.0

	// SnakeTrailSampleInterval: minimum distance head must move before trail sample
	SnakeTrailSampleInterval = 0.5
)

// Snake spawn parameters
const (
	SnakeDefaultSegmentCount = 8
	SnakeSpawnIntervalTicks  = 3 // Ticks between segment spawns during initial spawn
)

// Snake physics (floats for parameter definition)
const (
	SnakeBaseSpeed = 12.0
	SnakeMaxSpeed  = 25.0
	// SnakeHomingAccel is sized against the cornering brake, which drags even on
	// course and so sets the cruise: about 19 cells/s on a direct path, 24 on the
	// flow field
	SnakeHomingAccel = 42.0
	SnakeDrag        = 0.94

	// Arrival steering: within SnakeArrivalRadius cells the drag gains up to
	// SnakeArrivalDragBoost times itself, and inside SnakeDeadZone it snaps
	SnakeArrivalRadius    = 2.0
	SnakeArrivalDragBoost = 2.0
	SnakeDeadZone         = 0.5
	SnakeRestitution      = 0.3

	// Spring constants for body member kinetic behavior
	SnakeSpringStiffness     = 18.0
	SnakeSpringVelocityScale = 0.82 // Velocity kept per update
	SnakeSpringMaxForce      = 40.0 // Clamp to prevent explosion
)

// Snake combat
const (
	CombatInitialHPSnakeHead      = 50
	CombatInitialHPSnakeMemberMax = 50 // Head-adjacent segment (10x base)
	CombatInitialHPSnakeMemberMin = 5  // Tail segment (base)
)

// Snake damage values
const (
	SnakeDamageHeat         = 10
	SnakeShieldDrainPerTick = 500
)

// Pre-computed values
var (
	// Squared for distance comparison without sqrt
	SnakeTrailSampleIntervalSq = SnakeTrailSampleInterval * SnakeTrailSampleInterval
)
