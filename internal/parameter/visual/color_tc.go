package visual

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/parameter"
)

// color.RGB color definitions for all game systems
var (
	// General colors for various uses
	RgbBlack   = color.Black
	RgbWhite   = color.White
	RgbRed     = color.Red
	RgbOrange  = color.Amber
	RgbYellow  = color.Yellow
	RgbGreen   = color.Lime
	RgbCyan    = color.Cyan
	RgbBlue    = color.Blue
	RgbMagenta = color.Magenta

	RgbSoftGold       = color.PaleGold
	RgbElectricViolet = color.ElectricViolet

	RgbBackground = color.Gunmetal // Tokyo Night background

	// RgbVoid presents the non-playable margin left inside the game area when the
	// map is smaller than the viewport. Distinct from RgbBackground so the
	// playable boundary reads as a boundary without spending a map row on a drawn
	// border; setting it to RgbBackground restores the undifferentiated look.
	RgbVoid = color.Black

	// Glyph colors - all dark/normal/bright levels have minimum floor to prevent perceptual blackout at low alpha
	RgbGlyphBlueDark   = color.CobaltBlue
	RgbGlyphBlueNormal = color.Cornflower
	RgbGlyphBlueBright = color.LightBlue

	RgbGlyphGreenDark   = color.DarkGreen
	RgbGlyphGreenNormal = color.BrightGreen
	RgbGlyphGreenBright = color.NeonGreen

	RgbGlyphRedDark   = color.Brick
	RgbGlyphRedNormal = color.BrightRed
	RgbGlyphRedBright = color.Salmon

	RgbGlyphGold  = color.Yellow
	RgbGlyphWhite = color.White
	// RgbGoldWorn is what a gold glyph whitens to as a shield takes its pickup time
	RgbGoldWorn = color.White

	RgbDecay             = color.Teal
	RgbBlossom           = color.LightPink
	RgbDrain             = color.VibrantCyan
	RgbMaterialize       = color.BrightCyan
	RgbMaterializeNugget = RgbNuggetOrange // the beacon's beams, the nugget's own color

	RgbDustDark   = color.DarkGray
	RgbDustNormal = color.MidGray
	RgbDustBright = color.LightGray

	RgbIndicator           = color.Silver
	RgbStatusBar           = color.White
	RgbTruncateIndicator   = color.Black
	RgbTruncateIndicatorBg = color.Orange
	RgbCursor              = color.Orange // every typing cursor, the command line's and each overlay field's
	RgbStatusCursorBg      = color.Black

	RgbPingHighlight  = color.DimGray
	RgbPingLineNormal = color.Charcoal
	RgbPingOrange     = color.DarkAmber
	RgbPingGreen      = color.BlackGreen
	RgbPingRed        = color.BlackRed
	RgbPingBlue       = color.DeepNavy
	RgbCursorNormal   = color.Orange
	RgbCursorInsert   = color.White

	// RgbPeerCursorText is what a peer's cell character is drawn in. One color
	// for every slot: the background is what says which participant this is, so
	// the character only has to stay readable against all of them.
	RgbPeerCursorText = color.Black

	// Boost glow effect
	RgbBoostGlow = color.HotPink

	// A guard's glass: its body's tint, its rim and glint, and a crack's shade
	RgbBoostGlass      = color.RGB{R: 196, G: 228, B: 248}
	RgbBoostGlassRim   = color.IceCyan
	RgbBoostGlassCrack = color.DeepNavy

	// A gale's blades: the pale air of their body, the white along the edge that
	// leads and the shade where they trail
	RgbBoostGale      = color.AliceBlue
	RgbBoostGaleEdge  = color.White
	RgbBoostGaleShade = color.RGB{R: 156, G: 214, B: 244}

	// A blade's middle, the steel about it and the light it trails
	RgbBoostBladeEdge  = color.NearWhite
	RgbBoostBladeSteel = color.RGB{R: 120, G: 170, B: 210}
	RgbBoostBladeTrail = color.CobaltBlue

	// A quad's bands: their dark edges, their middle from as it lights to as it
	// ends, the piece running round each, the light they catch and their shards
	RgbBoostQuadEdge  = color.RGB{R: 14, G: 12, B: 16}
	RgbBoostQuadFresh = color.RGB{R: 250, G: 246, B: 236}
	RgbBoostQuadWarm  = color.RGB{R: 250, G: 150, B: 60}
	RgbBoostQuadSpent = color.DarkCrimson
	RgbBoostQuadPiece = color.Cyan
	RgbBoostQuadGlint = color.White
	RgbBoostQuadShard = color.Silver

	// A chain's links: bright, a glint running out along them, and the shade
	// they darken to as their body comes to rest, the dust's they then are; and
	// the ring round its shield while it burns, no gray a dust glyph could be
	RgbBoostChain      = color.LightGray
	RgbBoostChainGlint = color.White
	RgbBoostChainDark  = RgbDustDark
	RgbBoostChainRing  = color.RGB{R: 170, G: 120, B: 255}

	// A sweep's rays: vermilion, deeper at the sides, cyan pulses running out along each
	RgbBoostSweepCore  = color.RGB{R: 240, G: 78, B: 52}
	RgbBoostSweepSides = color.RGB{R: 190, G: 44, B: 36}
	RgbBoostSweepPiece = color.RGB{R: 110, G: 14, B: 18}

	// A Wraith's field and its glow, pale and cool; on a console the glow lights
	// Wraith256Rim's green white, where a paler green would fall to the rim's own
	RgbWraithField = color.RGB{R: 196, G: 210, B: 226}
	RgbWraithGlow  = color.RGB{R: 225, G: 235, B: 242}

	// Splash colors
	RgbSplashWhite = color.DimSilver
	RgbSplashCyan  = color.VibrantCyan

	// Nugget colors
	RgbNuggetOrange = color.Orange
	RgbNuggetDark   = color.SaddleBrown
	RgbCursorError  = color.Red
	RgbTrailGray    = color.LightGray

	// Status bar backgrounds
	RgbModeNormalBg  = color.LightSkyBlue
	RgbModeVisualBg  = color.PaleGold
	RgbModeInsertBg  = color.LightGreen
	RgbModeSearchBg  = color.Orange
	RgbModeCommandBg = color.MutedPurple
	RgbEnergyBg      = color.White
	RgbBoostBg       = color.Pink
	RgbStatusText    = color.Black

	// Session link health: settled, degrading, unable to keep its guarantee
	RgbNetGoodBg = color.MintGreen
	RgbNetWarnBg = color.Amber
	RgbNetBadBg  = color.Red

	// Runtime Metrics Backgrounds
	RgbFpsBg = color.Cyan
	RgbGtBg  = color.PaleGold
	RgbApmBg = color.LimeGreen

	// Tracer colors: the gun's streak, by the cursor's polarity
	RgbTracerPositive = color.Yellow
	RgbTracerNegative = color.MediumPurple

	// Flash colors
	RgbRemovalFlash = color.Ivory

	// Explosion gradient (Neon/Cyber theme)
	RgbExplosionCore = color.IceCyan
	RgbExplosionMid  = color.Cyan
	RgbExplosionEdge = color.DeepIndigo

	// RgbFireballSmoke is the light a fireball's smoke adds to what it drifts over
	RgbFireballSmoke = color.RGB{R: 30, G: 27, B: 26}

	// Combat
	RgbCombatEnraged  = color.BrightRed
	RgbCombatHitFlash = color.Yellow

	// Quasar
	RgbQuasarShield = color.VibrantCyan

	// Swarm
	RgbSwarmChargeLine = color.LightOrchid
	RgbSwarmTeleport   = color.SoftLavender

	// RgbLandingBlink is the landing marker's cycle: white, red, then pink
	RgbLandingBlink = [...]color.RGB{color.White, color.BrightRed, color.HotMagenta}

	// Orb sigil colors
	RgbOrbRod       = color.BrightCyan
	RgbOrbLauncher  = color.TigerOrange
	RgbOrbDisruptor = color.MintGreen
	RgbOrbTurret    = color.Cornflower
	RgbOrbEmitter   = color.HotPink
	RgbOrbFlash     = color.White

	// Orb corona colors (dimmer than sigil for glow effect)
	RgbOrbCoronaRod       = color.DimCyan
	RgbOrbCoronaLauncher  = color.BurntOrange
	RgbOrbCoronaDisruptor = color.SageGreen
	RgbOrbCoronaTurret    = color.SteelBlue
	RgbOrbCoronaEmitter   = color.PaleVioletRed

	// Missile: Deep Orange
	RgbMissileChildBody       = color.TigerOrange
	RgbMissileChildTrailStart = color.Bronze
	RgbMissileChildTrailEnd   = color.Sienna

	// Mounted launcher's missile: red
	RgbMissileHostileBody       = color.BrightRed
	RgbMissileHostileTrailStart = color.Brick
	RgbMissileHostileTrailEnd   = color.Oxblood

	// Missile impact explosion (warm palette)
	RgbMissileExplosionCore = color.Ivory
	RgbMissileExplosionMid  = color.WarmOrange
	RgbMissileExplosionEdge = color.Rust

	// Pulse effect colors (polarity-based, and a mounted disruptor's)
	RgbPulsePositive = color.Buttercream
	RgbPulseNegative = color.Orchid
	RgbPulseHostile  = color.Vermilion

	// Ray colors: a white core, sides in the tracer's polarity colors or a mount's red
	RgbRayCore     = color.White
	RgbRayPositive = RgbTracerPositive
	RgbRayNegative = RgbTracerNegative
	RgbRayHostile  = color.BrightRed

	// Audio indicator colors
	RgbAudioBothOff     = color.IndianRed
	RgbAudioMusicOnly   = color.OliveYellow
	RgbAudioEffectsOnly = color.LeafGreen
	RgbAudioBothOn      = color.MediumBlue

	// Energy meter blink colors
	RgbEnergyBlinkBlue  = color.BabyBlue
	RgbEnergyBlinkGreen = color.PaleGreen
	RgbEnergyBlinkRed   = color.LightCoral
	RgbEnergyBlinkWhite = color.White

	// Overlay colors
	RgbOverlayBorder      = color.Cyan
	RgbOverlayBg          = color.Obsidian
	RgbOverlayText        = color.White
	RgbOverlayTitle       = color.Yellow
	RgbOverlayHeader      = color.Gold
	RgbOverlayKey         = color.Silver
	RgbOverlayValue       = color.PastelGreen
	RgbOverlayHint        = color.Gray
	RgbOverlaySeparator   = color.IronGray
	RgbOverlayPinned      = color.Gold
	RgbOverlaySelected    = color.Orange
	RgbOverlayScrollThumb = color.Cyan
	RgbOverlayScrollTrack = color.IronGray

	// The start screen in lixen.com's dark theme: its page, the primary button the prompt
	// is drawn as, and the ghost button for help, framed in the primary's blue
	RgbStartBg         = color.RGB{R: 17, G: 17, B: 27}
	RgbStartButton     = color.RGB{R: 37, G: 99, B: 235}
	RgbStartButtonText = color.White
	RgbStartGhost      = RgbStartButton
	RgbStartGhostText  = color.RGB{R: 142, G: 162, B: 255}
	// The button that asks to reset an identity: the site's red in a yellow ring, as the page's
	RgbStartIdentity     = color.RGB{R: 248, G: 113, B: 113}
	RgbStartIdentityRing = color.RGB{R: 250, G: 204, B: 21}

	// Pinned stats HUD
	RgbHudBg     = color.Obsidian
	RgbHudHeader = color.Gold
	RgbHudKey    = color.Silver
	RgbHudValue  = color.PastelGreen

	// Status bar auxiliary colors
	RgbColorModeIndicator = color.LightGray
	RgbLastCommandText    = color.Yellow
	RgbSearchInputText    = color.White
	RgbCommandInputText   = color.White
	RgbStatusMessageText  = color.LightGray

	// An announcement on the line, apart from the key cell's yellow, and the band that
	// crosses it: from the text's color through the mid to the crest, and back
	RgbStatusAnnounce      = color.Orange
	RgbStatusAnnounceMid   = color.Yellow
	RgbStatusAnnounceCrest = color.Lime

	// The console's stamps, and its edge's line and title
	RgbConsoleStamp = color.Gray
	RgbConsoleEdge  = color.Cyan
	RgbConsoleTitle = color.Yellow

	// Wall colors
	RgbWallStone = color.Taupe

	// Shield
	RgbLootShieldBorder = color.PalePink

	// Loot glow colors
	RgbLootRodGlow       = color.PaleCyan
	RgbLootLauncherGlow  = color.PaleLemon
	RgbLootDisruptorGlow = color.PaleMint
	RgbLootTurretGlow    = color.LightSkyBlue
	RgbLootEmitterGlow   = color.LightPink
	RgbLootGunGlow       = color.PaleGold
	RgbLootEnergyGlow    = color.HotMagenta
	RgbLootEnergySigil   = color.LemonYellow
	RgbLootHeatSigil     = color.Coral
	RgbLootHeatGlow      = color.LightRose

	// Storm attack effect colors
	RgbStormGreenPulse = color.EmeraldGreen

	// Bullet colors
	RgbBulletStormRed    = color.RoseRed
	RgbBulletStormRedDim = color.DarkRust
	RgbBulletPlayer      = color.Cornflower
	RgbBulletPlayerDim   = color.SteelBlue

	// Muzzle flash colors
	RgbMuzzleFlashBase = color.Mango
	RgbMuzzleFlashTip  = color.Chocolate

	// Ember: Low heat (warm orange-red)
	RgbEmberCoreLow = color.Apricot
	RgbEmberMidLow  = color.FlameOrange
	RgbEmberEdgeLow = color.BurntSienna
	RgbEmberRingLow = color.DarkPlum

	// Ember: High heat (white-hot with blue tinge)
	RgbEmberCoreHigh = color.AliceBlue
	RgbEmberMidHigh  = color.White
	RgbEmberEdgeHigh = color.Terracotta
	RgbEmberRingHigh = color.BlueCharcoal
)

// StormCircleColors - neon base colors (saturated 1.3x in renderer)
var StormCircleColors = []color.RGB{
	color.BrightLime, // Lime
	color.RoseRed,    // Magenta
	color.DodgerBlue, // Cyan
}

// LightningTrueColorLUT is TrueColor gradient endpoints per lightning color type
// Index by LightningColorType to get (core, hot) RGB pair
// Core = base color at end of life, Hot = bright color at full life
var LightningTrueColorLUT = [5][2]color.RGB{
	{color.VibrantCyan, color.White},       // Cyan
	{color.Brick, color.MistyRose},         // Red
	{color.DarkGold, color.Cream},          // Gold
	{color.MediumGreen, color.Honeydew},    // Green
	{color.DarkViolet, color.PaleLavender}, // Purple
}

// GlyphColorLUT maps [GlyphType][GlyphLevel] to RGB
// Type indices: 0=Green, 1=Blue, 2=Red, 3=White, 4=Gold
// Level indices: 0=Dark, 1=Normal, 2=Bright
var GlyphColorLUT = [5][3]color.RGB{
	{RgbGlyphGreenDark, RgbGlyphGreenNormal, RgbGlyphGreenBright},
	{RgbGlyphBlueDark, RgbGlyphBlueNormal, RgbGlyphBlueBright},
	{RgbGlyphRedDark, RgbGlyphRedNormal, RgbGlyphRedBright},
	{RgbGlyphWhite, RgbGlyphWhite, RgbGlyphWhite},
	{RgbGlyphGold, RgbGlyphGold, RgbGlyphGold},
}

// SceneryDepthMix is how far each scenery layer's color stands from the background
// toward its type's bright color, by level far to near, so depth reads as haze
var SceneryDepthMix = [3]float64{0.28, 0.52, 0.85}

// RgbPeerCursor is one background color per roster slot, for the cursors this
// instance does not drive. They are chosen apart from RgbCursorNormal and
// RgbCursorInsert rather than merely from each other: the question a player asks
// of this color is "is that me", and only then "which of them is it".
var RgbPeerCursor = [...]color.RGB{
	color.VibrantCyan,
	color.HotPink,
	color.LightGreen,
	color.PaleGold,
	color.MutedPurple,
	color.LightSkyBlue,
	color.Sienna,
	color.Silver,
}

// RgbConsoleKind is a message's color in the console by its kind: what was typed
// apart from what answered it, an error or alert apart from both, and an
// announcement in the color the status line showed it in
var RgbConsoleKind = [parameter.StatusKindCount]color.RGB{
	parameter.StatusNotice:   RgbStatusMessageText,
	parameter.StatusProgress: RgbStatusMessageText,
	parameter.StatusInput:    color.SkyTeal,
	parameter.StatusError:    color.Salmon,
	parameter.StatusAlert:    color.Yellow,
	parameter.StatusAnnounce: RgbStatusAnnounce,
	parameter.StatusGoal:     RgbStatusMessageText,
}
