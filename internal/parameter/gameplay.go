package parameter

import "time"

// Heat System
const (
	// HeatMax is the maximum value for the heat meter (100%)
	HeatMax = 100

	// HeatMaxOverheat is the maximum overheat to trigger overheat event
	HeatMaxOverheat = HeatMax // currently double heat amount

	// HeatTypingErrorPenalty is the heat penalty when wrong character typed in insert mode
	HeatTypingErrorPenalty = 10

	SpecialAttackHeatCost = 1

	// HeatBurstFlashDuration is the time burst flash indicator is shown on heat bar
	HeatBurstFlashDuration = 150 * time.Millisecond

	EmberDecayInterval = 250 * time.Millisecond
	EmberDecayAmount   = 1

	// A cursor's burst meter fills to BurstFull by BurstPerHeat for each heat it
	// gains and BurstPerShieldHit for each hit its shield takes
	BurstFull         = 100
	BurstPerHeat      = 1
	BurstPerShieldHit = 1
)

// Energy System
const (
	// EnergyBlinkTimeout is the duration for energy blink
	EnergyBlinkTimeout = 200 * time.Millisecond

	// ErrorBlinkTimeout is the duration for error cursor flash
	ErrorBlinkTimeout = 200 * time.Millisecond

	// DamageMultiplierMax is where an endless run's cycle steps stop, keeping a
	// penalty it scales, and a factor a capture names, far inside an int64
	DamageMultiplierMax = 1 << 20
)

// Glyph Energy
const (
	EnergyBaseBlue  = 2
	EnergyBaseGreen = 1
	EnergyBaseRed   = -2
)

// Boost Mechanics
const (
	// BoostBaseDuration is the initial duration when boost is activated
	BoostBaseDuration = 500 * time.Millisecond

	// BoostExtensionDuration is how long each correct character or credited kill extends an active boost
	BoostExtensionDuration = 500 * time.Millisecond
)

// God Mode
const (
	GodEnergyAmount = 1_000_000_000 // within int32, so a 32-bit fork needs no change here
)

// Character Spawn Logic
const (
	SpawnIntervalMs   = 1000
	MaxPlacementTries = 3
)

// Spawn Exclusion Zones
const (
	// CursorExclusionX is horizontal distance from cursor that blocks spawn
	CursorExclusionX = 5
	// CursorExclusionY is vertical distance from cursor that blocks spawn
	CursorExclusionY = 3
)

// Spawn Rate Management
const (
	// SpawnDensityLowThreshold is the entity density below which spawn rate increases
	SpawnDensityLowThreshold = 0.1 // Below: 2x spawn rate

	// SpawnDensityHighThreshold is the entity density above which spawn rate decreases
	SpawnDensityHighThreshold = 0.25 // Above: 0.5x spawn rate

	// Spawn rate multipliers
	SpawnRateFast   = 2.0  // Used when density < low threshold
	SpawnRateNormal = 1.0  // Used when density is between thresholds
	SpawnRateSlow   = 0.02 // Used when density > high threshold
)

// Positions Finding
const (
	// DrainSpawnMaxRetries is the maximum number of retries for finding valid drain spawn position
	DrainSpawnMaxRetries = 10

	// GoldSpawnMaxAttempts is the maximum number of attempts to find valid gold sequence position
	GoldSpawnMaxAttempts = 100

	// MotionJumpSearchMaxRadius bounds the fallback search for an unblocked map
	// origin, center, or end target.
	MotionJumpSearchMaxRadius = 20
)

// Macro and Mouse
const (
	// MacroPlaybackInterval is delay between each macro intent during playback
	MacroPlaybackInterval = WeaponCooldownMain

	// MouseRepeatInterval is the delay between mouse events when click button is held
	MouseRepeatInterval = WeaponCooldownMain

	// AutoFireInterval is the delay between fire requests while auto-fire is active
	AutoFireInterval = WeaponCooldownMain

	// MenuHoldDuration is how long a left press held on the status bar summons the
	// configuration menu, as Ctrl-G does: a hold is input, so it runs on the wall clock [wall]
	MenuHoldDuration = 600 * time.Millisecond

	// MenuHoldSlack is how many cells a held press may drift and still be the same hold
	MenuHoldSlack = 1

	// MouseDoubleClickWindow is how soon a second left press near the first fires
	// special as well, for a finger with no right button: Android's own double-tap
	// timeout [wall]. MouseDoubleClickSlackPercent is how far apart the two may land,
	// as hundredths of the screen's width in cells and at least one: a finger's
	// jitter on a phone's 6 px cells, where a press farther off is play however fast
	MouseDoubleClickWindow       = 300 * time.Millisecond
	MouseDoubleClickSlackPercent = 2

	// StepWalkDuration is the game time a stepped cursor takes over one block of its
	// map's step, its cells evenly spaced, so a block across and a block down are
	// one beat
	StepWalkDuration = 150 * time.Millisecond
)

// Initial input state, applied once at GameContext construction, changed state persist through game reset
const (
	// DefaultMouseFreeMode enables cursor tracking of bare mouse motion at startup
	DefaultMouseFreeMode = true
)

// Buttons: one row a scenario lays across the middle of the map
const (
	ButtonGap      = 2  // columns between neighbors and at each end of the row
	ButtonMaxWidth = 16 // a wide map leaves the row centered rather than stretched

	// A button takes up to a ButtonHeightShare-th of the map's height, enough at 80x24
	// for a splash digit's nine ink rows; ButtonMaxHeight leaves a row above and below
	ButtonHeightShare = 2
	ButtonMaxHeight   = 11

	// ButtonPressLight lights a pressed button; a pointer press holds it lit until release
	ButtonPressLight = 300 * time.Millisecond
)
