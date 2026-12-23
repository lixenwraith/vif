package render

// RenderPriority determines render order. Lower values render first
type RenderPriority int

const (
	// === Background Layer ===
	PriorityBackground RenderPriority = iota
	PriorityPing

	// === Environment ===
	PriorityWall
	PriorityChargeLine
	PriorityVision // an image over the ground, under all that stands on it

	// === Base Entities ===
	PrioritySigil
	PriorityGlyph
	PriorityGold
	PriorityNugget

	// === Particles ===
	// What a species left behind: the flash of a glyph it plowed through, a
	// wall's fadeout, an explosion, a spirit. The species draws over them all.
	PriorityFlash
	PriorityFadeout
	PriorityExplosion
	PrioritySpirit
	PriorityPulseGlow // a glowing pulse lies under the species it rides

	// === Species (back to front) ===

	// Background species, rendered first,
	// Foreground species with depth, rendered last
	PriorityDevourer // the map's edges, under every body that crosses them
	PriorityPylon
	PriorityTower
	PriorityStorm
	PriorityKraken
	PriorityEye
	PrioritySnake
	PriorityDrain
	PriorityQuasar
	PrioritySwarm
	PriorityBehavior
	PriorityHealthBar // Body-centered bars must compose over species geometry.

	// === Tracer ===
	PriorityTracer

	// === Materialize Effects ===
	PriorityMaterialize
	PriorityTeleportLine

	// === Field Effects ===
	PriorityShield
	PriorityEmber
	PriorityBoost      // a quad's bands cover the ember they stand round
	PriorityVisionLift // over the fields alone, which would veil it
	PriorityOrb
	PriorityLightning
	PriorityMissile
	PriorityPulse
	PriorityRay
	PriorityBullet

	// === Overlays ===
	PrioritySquare  // Opaque blocks over its cursor's shield, so the shield and every field pass behind
	PriorityLanding // Over the player's fields, so a shield's rim never hides it
	PriorityButton  // Opaque, so every map layer under it passes behind
	PrioritySplash
	PriorityMarker

	// === Post-Processing (order matters) ===
	PrioritySight // over every map layer, so darkness hides them all; the cursor draws after
	PriorityGrayout
	PriorityStrobe
	PriorityDim

	// === UI Layer ===
	PriorityHeat
	PriorityIndicator
	PriorityStatusBar
	// Peers before the local cursor, so an overlap resolves in favor of the one
	// the player is steering.
	PriorityPeerCursor
	PriorityCursor
	// Over the whole game while the launch waits for its press, under the overlays
	// its held game still opens
	PriorityStartScreen

	// === Debug/Overlay ===
	PriorityFlowField
	PriorityPinnedState
	PriorityOverlay
	PriorityDebug
)

// ClipsToPlayfield confines simulation layers, sight and the cursors to the map,
// including when it is smaller than the viewport. Grayout, strobe, dim, heat, the
// indicators, the status bar, the start screen and debug overlays address the
// whole screen.
func (p RenderPriority) ClipsToPlayfield() bool {
	switch p {
	case PriorityGrayout, PriorityStrobe, PriorityDim,
		PriorityHeat, PriorityIndicator, PriorityStatusBar, PriorityStartScreen,
		PriorityFlowField, PriorityPinnedState, PriorityOverlay, PriorityDebug:
		return false
	default:
		return true
	}
}
