package manifest

// ComponentDef defines a component for registration, store generation, and the
// domain audit. Domain is "shared", "player", or "" when the bit attaches in either.
type ComponentDef struct {
	Field  string // ComponentStore field name (e.g., "Drain")
	Type   string // Type name without package (e.g., "DrainComponent")
	Domain string // Entity domain the bit may attach to; "" = either
}

// SystemDef declares a system: its registry key, constructor, domain profile, and
// the systems it depends on. Order in slice determines ActiveSystems() order.
type SystemDef struct {
	Name        string   // Registry key (e.g., "drain")
	Constructor string   // Constructor name without package (e.g., "NewDrainSystem")
	Domain      string   // Domain profile: "shared", "player" or "dual"
	Requires    []string // Systems this one cannot function without
	Optional    []string // Systems whose absence only degrades this one
	Capability  string   // Optional local-only implementation capability, currently "audio"
	// Snapshot is "state" when future-affecting private state needs a SharedStateSaver.
	// The declaration test checks the implementation against this D-19 obligation.
	Snapshot string
}

// RendererDef defines a renderer for registration; Renderers says how they order
type RendererDef struct {
	Name        string // Registry key (e.g., "drain")
	Constructor string // Constructor name without package (e.g., "NewDrainRenderer")
	Priority    string // Priority constant without package (e.g., "PriorityDrain")
}

// Components is the authoritative component list. The generator derives from it the
// engine's Component stores (initComponents), entity removal, the componentDomains
// audit table and the snapshot code.
var Components = []ComponentDef{
	// --- Core Gameplay ---
	// Glyph is player except gold sequence members, which are shared composite members
	{"Glyph", "GlyphComponent", ""},
	{"Sigil", "SigilComponent", ""},
	{"Nugget", "NuggetComponent", "player"},
	{"Cursor", "CursorComponent", "shared"},
	{"Wraith", "WraithComponent", "shared"},
	{"WraithStats", "WraithStatsComponent", "shared"},
	{"Protection", "ProtectionComponent", ""},
	{"Kinetic", "KineticComponent", ""},
	{"Wall", "WallComponent", "shared"},
	{"Loot", "LootComponent", "player"},
	{"Gateway", "GatewayComponent", "shared"},

	// --- Player State ---
	{"Energy", "EnergyComponent", "shared"},
	{"Heat", "HeatComponent", "shared"},
	// Shield is cursor and quasar state, and the loot pickup glow
	{"Shield", "ShieldComponent", ""},
	{"Boost", "BoostComponent", "shared"},
	{"Weapon", "WeaponComponent", "shared"},
	{"Orb", "OrbComponent", "player"},
	{"Ping", "PingComponent", "shared"},
	{"CursorView", "CursorViewComponent", "shared"},

	// --- Entity Behaviors ---
	{"Particle", "ParticleComponent", "player"},
	{"Tracer", "TracerComponent", "player"},
	{"Navigation", "NavigationComponent", ""},
	{"Combat", "CombatComponent", ""},
	{"Genotype", "GenotypeComponent", "shared"},
	{"Lightning", "LightningComponent", "player"},
	{"Missile", "MissileComponent", "player"},
	{"Mount", "MountComponent", "shared"},
	{"Ray", "RayComponent", ""},
	// Pulse is its firer's: a cursor's player, a mount's shared
	{"Pulse", "PulseComponent", ""},
	{"Spirit", "SpiritComponent", ""},
	{"Chain", "ChainComponent", "player"},
	{"Materialize", "MaterializeComponent", ""},

	// --- Species ---
	{"Target", "TargetComponent", "shared"},
	{"TargetAnchor", "TargetAnchorComponent", "shared"},
	{"Drain", "DrainComponent", "player"},
	{"Quasar", "QuasarComponent", "shared"},
	{"Swarm", "SwarmComponent", "shared"},
	{"Storm", "StormComponent", "shared"},
	{"StormCircle", "StormCircleComponent", "shared"},
	{"Bullet", "BulletComponent", "player"},
	{"Pylon", "PylonComponent", "shared"},
	{"Snake", "SnakeComponent", "shared"},
	{"SnakeHead", "SnakeHeadComponent", "shared"},
	{"SnakeBody", "SnakeBodyComponent", "shared"},
	{"SnakeMember", "SnakeMemberComponent", "shared"},
	{"Eye", "EyeComponent", "shared"},
	{"Tower", "TowerComponent", "shared"},
	{"Square", "SquareComponent", "shared"},
	{"Kraken", "KrakenComponent", "shared"},
	{"Devourer", "DevourerComponent", "shared"},
	{"DevourerGut", "DevourerGutComponent", "shared"},
	{"Behavior", "BehaviorComponent", "shared"},

	// --- Composite ---
	{"Header", "HeaderComponent", "shared"},
	{"Member", "MemberComponent", "shared"},
	{"Gold", "GoldComponent", "shared"},

	// --- Effects ---
	{"Flash", "FlashComponent", "player"},
	{"Fadeout", "FadeoutComponent", "player"},
	{"Splash", "SplashComponent", "player"},
	{"Vision", "VisionComponent", "player"},
	{"Marker", "MarkerComponent", ""},
	{"Button", "ButtonComponent", "shared"},

	// --- Lifecycle ---
	{"Death", "DeathComponent", ""},
	{"Timer", "TimerComponent", ""},
}

// Systems is the authoritative system list: order, construction, domain profile, and dependencies.
// Capability may vary only local systems; it is deliberately outside the simulation fingerprint.
// Generator produces BuildSystems, ActiveSystems, systemProfiles and systemSnapshots.
var Systems = []SystemDef{
	// --- Transport ---
	{Name: "network", Constructor: "NewNetworkSystem", Domain: "dual",
		Requires: []string{"cursor"}}, // replays a peer's crossings in the domain their producer stamped (D-7); sole writer of a remote cursor's owner-authored set (D-13)

	// --- Core / Frame Setup ---
	{Name: "cursor", Constructor: "NewCursorSystem", Domain: "shared"},                                    // creates the shared cursor; replicated creation order (D-11); the roster is the dependency root
	{Name: "transient", Constructor: "NewTransientSystem", Domain: "player", Requires: []string{"timer"}}, // owns per-instance overlays, visions, explosion presentation, a Kraken's burn, a Devourer's recede and a maze's fade-in (D-6)
	{Name: "camera", Constructor: "NewCameraSystem", Domain: "player", Requires: []string{"cursor"}},      // per-instance view follows the local cursor

	// --- Player State: owner-authored cursor components (D-13) ---
	{Name: "energy", Constructor: "NewEnergySystem", Domain: "player", Requires: []string{"cursor"}},                               // owns cursor energy
	{Name: "shield", Constructor: "NewShieldSystem", Domain: "player", Requires: []string{"cursor"}, Optional: []string{"energy"}}, // owns cursor shield state; energy funds it
	{Name: "heat", Constructor: "NewHeatSystem", Domain: "player", Requires: []string{"cursor"}},                                   // owns cursor heat
	{Name: "boost", Constructor: "NewBoostSystem", Domain: "player", Requires: []string{"cursor", "timer"},
		Optional: []string{"energy", "combat", "particle", "spirit"}}, // owns cursor boost state and its chains; a kind's hits cross as its cursor's (D-3), its shards and dust are each instance's own
	{Name: "weapon", Constructor: "NewWeaponSystem", Domain: "player",
		Requires: []string{"cursor", "energy"}, Optional: []string{"combat", "glyph", "particle", "pulse"}}, // only the owner simulates a cursor's weapons and tracers (D-2, D-13)

	// --- Input Processing ---
	{Name: "typing", Constructor: "NewTypingSystem", Domain: "player", Requires: []string{"cursor"},
		Optional: []string{"glyph", "energy", "boost", "heat", "composite"}}, // consumes player glyphs and authors cursor state (D-13)

	// --- Composite / Structure ---
	{Name: "composite", Constructor: "NewCompositeSystem", Domain: "shared"}, // owns the shared header and member contract
	{Name: "wall", Constructor: "NewWallSystem", Domain: "shared", Snapshot: "state",
		Requires: []string{"composite"}, Optional: []string{"navigation"}}, // carries its generator, not a vmath stream, and the cave; pushes both domains (D-12)
	{Name: "tower", Constructor: "NewTowerSystem", Domain: "shared", Requires: []string{"composite"}, Optional: []string{"navigation", "combat"}}, // shared stream and composite species state
	{Name: "square", Constructor: "NewSquareSystem", Domain: "shared", Requires: []string{"cursor"},
		Optional: []string{"shield", "boost", "combat", "gateway", "weapon", "environment", "particle"}}, // shared blocks under its cursor's shield; its effects land through combat as that cursor's, a spell's death wave and its dust are each instance's own
	{Name: "gateway", Constructor: "NewGatewaySystem", Domain: "shared", Requires: []string{"navigation"}, Optional: []string{"eye", "snake", "swarm"}}, // shared route anchor; gated species are optional

	// --- Entity Behaviors ---
	{Name: "loot", Constructor: "NewLootSystem", Domain: "player", Requires: []string{"timer"},
		Optional: []string{"death", "energy", "weapon", "heat", "explosion", "combat"}}, // rolled per participant against owner-authored inventory; reward handlers are optional (D-6), and a drop blowing up crosses through an explosion request (D-3)
	{Name: "glyph", Constructor: "NewGlyphSystem", Domain: "player", Optional: []string{"environment"}}, // player stream and entities from corpus and map; an active drift moves placement to the upwind edge
	{Name: "nugget", Constructor: "NewNuggetSystem", Domain: "player",
		Requires: []string{"timer"}, Optional: []string{"materialize", "energy", "heat"}}, // personal: each participant owns its spawn, collection and reward
	{Name: "particle", Constructor: "NewParticleSystem", Domain: "player", Requires: []string{"timer"}, Optional: []string{"glyph", "death", "explosion"}}, // behavior-selected player particles; dust detonation optionally crosses through explosion
	{Name: "pickup", Constructor: "NewPickupSystem", Domain: "player", Requires: []string{"cursor"},
		Optional: []string{"gold", "shield", "heat"}}, // each owner works its own cursor's shield on the gold it covers, and the work crosses (D-3)
	{Name: "gold", Constructor: "NewGoldSystem", Domain: "shared", Snapshot: "state", // sequence liveness and its header live outside any store; its deadline rides the header's timer
		Requires: []string{"composite", "timer"}, Optional: []string{"nugget", "energy", "splash"}}, // contested: the composite sequence is shared, the reward owner-authored

	// --- Spawning / Materialize ---
	{Name: "materialize", Constructor: "NewMaterializeSystem", Domain: "dual", Requires: []string{"timer"}}, // stamped from the requester (D-7); every spawn passes this gate, timed by its deadline timer
	{Name: "fuse", Constructor: "NewFuseSystem", Domain: "dual", Requires: []string{"materialize", "spirit", "timer"},
		Optional: []string{"drain", "quasar", "swarm"}}, // a fusion's player spirits or materialize hold its spawn, whose land request crosses (D-3)
	{Name: "spirit", Constructor: "NewSpiritSystem", Domain: "dual", Requires: []string{"timer"}}, // creates in the requesting domain, currently from the fuse's player-domain fusions (D-7)

	// --- Projectiles ---
	{Name: "lightning", Constructor: "NewLightningSystem", Domain: "player", Requires: []string{"timer"}, Optional: []string{"combat"}}, // player stream and request-created entities; combat is optional (D-8)
	{Name: "missile", Constructor: "NewMissileSystem", Domain: "player", Requires: []string{"weapon", "timer"},
		Optional: []string{"explosion", "combat"}}, // player missile impact crosses through an explosion request (D-3)

	// --- Movement / Collision ---
	{Name: "navigation", Constructor: "NewNavigationSystem", Domain: "shared", Snapshot: "state"}, // D-17 recompute phase; the field itself is re-derived at install      // derives flow fields and route graphs from the map and shared species
	{Name: "soft_collision", Constructor: "NewSoftCollisionSystem", Domain: "dual"},               // one impulse stream per occupant domain (D-8)

	// --- Combat ---
	{Name: "combat", Constructor: "NewCombatSystem", Domain: "dual", Requires: []string{"death"}}, // one knockback stream per target domain; every kill routes through death (D-8)

	// --- Species ---
	{Name: "drain", Constructor: "NewDrainSystem", Domain: "player", Requires: []string{"materialize", "timer"},
		Optional: []string{"heat", "navigation", "combat"}}, // player stream and entities; materialize gates every spawn and heat sets population
	{Name: "quasar", Constructor: "NewQuasarSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"navigation", "combat", "lightning"}}, // shared stream and composite species with a D-12 footprint sweep
	{Name: "swarm", Constructor: "NewSwarmSystem", Domain: "shared", Requires: []string{"composite", "timer"},
		Optional: []string{"navigation", "combat"}}, // shared stream and composite species with a D-12 footprint sweep
	{Name: "storm", Constructor: "NewStormSystem", Domain: "shared", Snapshot: "state", Requires: []string{"composite"}, // the live root lives outside any store
		Optional: []string{"navigation", "combat", "mount", "particle", "wall", "materialize"}}, // shared stream and composite species with a D-12 footprint sweep; a blue attack's swarm rides its materialize
	{Name: "kraken", Constructor: "NewKrakenSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"combat"}},
	{Name: "devourer", Constructor: "NewDevourerSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"combat"}}, // its footprints are derived from its frame, rebuilt as an install moves it
	{Name: "pylon", Constructor: "NewPylonSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"navigation", "combat"}}, // shared stream and composite species state
	{Name: "snake", Constructor: "NewSnakeSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"navigation", "combat"}}, // shared stream and composite species with a D-12 footprint sweep
	{Name: "eye", Constructor: "NewEyeSystem", Domain: "shared", Requires: []string{"composite"},
		Optional: []string{"navigation", "combat"}}, // shared stream and composite species with a D-12 footprint sweep
	{Name: "mount", Constructor: "NewMountSystem", Domain: "shared", Requires: []string{"timer"},
		Optional: []string{"bullet", "missile", "lightning", "pulse", "shield", "heat"}}, // mounts are shared host state; their shots and cursor hits are per-instance (D-2, D-6), a pulse shared
	{Name: "pulse", Constructor: "NewPulseSystem", Domain: "dual",
		Optional: []string{"explosion", "combat", "shield", "heat"}}, // each pulse in its firer's domain: a cursor's crosses its geometry (D-3), a mount's strikes cursors on their owners
	{Name: "bullet", Constructor: "NewBulletSystem", Domain: "player", Requires: []string{"timer"}, Optional: []string{"combat"}}, // player bullets; combat optionally resolves their hits

	// --- Particles / Effects: player-domain by D-6 ---
	{Name: "flash", Constructor: "NewFlashSystem", Domain: "player", Requires: []string{"timer"}},                 // request-created player effect
	{Name: "fadeout", Constructor: "NewFadeoutSystem", Domain: "player", Requires: []string{"timer"}},             // request-created player effect
	{Name: "marker", Constructor: "NewMarkerSystem", Domain: "shared", Requires: []string{"timer"}},               // request-created shared marker
	{Name: "button", Constructor: "NewButtonSystem", Domain: "shared", Requires: []string{"timer"}},               // request-created shared buttons, lit by request and by applied input crossings (D-3)
	{Name: "explosion", Constructor: "NewExplosionSystem", Domain: "shared", Requires: []string{"combat"}},        // combat-only consumer of crossed geometry; presentation is transient (D-3, D-6)
	{Name: "motion_marker", Constructor: "NewMotionMarkerSystem", Domain: "player", Requires: []string{"cursor"}}, // local-cursor marker (D-6)
	{Name: "splash", Constructor: "NewSplashSystem", Domain: "player", Requires: []string{"cursor", "timer"}},     // local-cursor viewport overlay (D-6)

	// --- Environment ---
	{Name: "environment", Constructor: "NewEnvironmentSystem", Domain: "dual", Snapshot: "state"}, // one shared wind stream/state and one shared drift, applied explicitly to player drains, shared species and player glyphs

	// --- Lifecycle ---
	{Name: "death", Constructor: "NewDeathSystem", Domain: "dual"},                              // routes one death batch per domain; effect systems subscribe to its output
	{Name: "timer", Constructor: "NewTimerSystem", Domain: "dual", Requires: []string{"death"}}, // expires entities of either domain through the death pipeline
	{Name: "adaptation", Constructor: "NewAdaptationSystem", Domain: "shared", Snapshot: "state",
		Requires: []string{"navigation"}}, // EXP3 route weights, pre-sampled pool and consumer head decide a spawned eye's route    // shared stream and route state; scores navigation graphs
	{Name: "genetic", Constructor: "NewGeneticSystem", Domain: "shared", Snapshot: "state",
		Optional: []string{"death", "adaptation"}}, // per-species GA populations behind the genetic registry // shared genotype state; observes lifecycle and route outcomes

	// --- Audio ---
	{Name: "audio", Constructor: "NewAudioSystem", Domain: "player", Capability: "audio"},                              // per-instance sound sink with no simulation writes
	{Name: "music", Constructor: "NewMusicSystem", Domain: "player", Optional: []string{"audio"}, Capability: "audio"}, // player stream; tracks intensity silently without audio
}

// ContextSystems deliberately stay separate from generated World-only
// construction. App registers them after GameContext exists; keeping their
// profiles here still subjects them to fingerprint, dependency, and domain
// validation without widening every ordinary system constructor.
var ContextSystems = []SystemDef{
	{Name: "meta", Constructor: "NewMetaSystem", Domain: "shared", Snapshot: "state"}, // world writes are replicated or the D-14 map writer; carries the kill counters, defeat latch and cycle multiplier that gate shared FSM regions
	{Name: "behavior", Constructor: "NewBehaviorSystem", Domain: "shared", Requires: []string{"composite", "timer"},
		Optional: []string{"navigation", "combat", "lightning", "materialize", "splash", "swarm", "quasar"}}, // takes the scenario's compiled programs; shared composite species with a D-12 footprint sweep, all state in its stores, an entrance's in its Shared materialize
}

// Renderers is the authoritative renderer list, drawn in render priority order with
// slice order breaking ties. The generator produces BuildRenderers.
var Renderers = []RendererDef{
	// --- Background / Grid ---
	{"ping", "NewPingRenderer", "PriorityPing"},
	{"chargeline", "NewChargeLineRenderer", "PriorityChargeLine"},

	// --- Environment ---
	{"wall", "NewWallRenderer", "PriorityWall"},
	{"vision", "NewVisionRenderer", "PriorityVision"},

	// --- Base Entities ---
	{"glyph", "NewGlyphRenderer", "PriorityGlyph"},
	{"sigil", "NewSigilRenderer", "PrioritySigil"},
	{"gold", "NewGoldRenderer", "PriorityGold"},
	{"healthbar", "NewHealthBarRenderer", "PriorityHealthBar"},

	// --- Particles: under the species that leave them ---
	{"flash", "NewFlashRenderer", "PriorityFlash"},
	{"fadeout", "NewFadeoutRenderer", "PriorityFadeout"},
	{"explosion", "NewExplosionRenderer", "PriorityExplosion"},
	{"spirit", "NewSpiritRenderer", "PrioritySpirit"},
	{"pulse_glow", "NewPulseGlowRenderer", "PriorityPulseGlow"},

	// --- Species (back to front) ---
	{"devourer", "NewDevourerRenderer", "PriorityDevourer"},
	{"pylon", "NewPylonRenderer", "PriorityPylon"},
	{"tower", "NewTowerRenderer", "PriorityTower"},
	{"eye", "NewEyeRenderer", "PriorityEye"},
	{"snake", "NewSnakeRenderer", "PrioritySnake"},
	{"drain", "NewDrainRenderer", "PriorityDrain"},
	{"quasar", "NewQuasarRenderer", "PriorityQuasar"},
	{"swarm", "NewSwarmRenderer", "PrioritySwarm"},
	{"behavior", "NewBehaviorRenderer", "PriorityBehavior"},
	{"storm", "NewStormRenderer", "PriorityStorm"},
	{"kraken", "NewKrakenRenderer", "PriorityKraken"},

	// --- Tracer ---
	{"tracer", "NewTracerRenderer", "PriorityTracer"},

	// --- Materialize ---
	{"materialize", "NewMaterializeRenderer", "PriorityMaterialize"},
	{"teleportline", "NewTeleportLineRenderer", "PriorityTeleportLine"},

	// --- Field Effects ---
	{"shield", "NewShieldRenderer", "PriorityShield"},
	{"ember", "NewEmberRenderer", "PriorityEmber"},
	{"boost", "NewBoostRenderer", "PriorityBoost"},
	{"vision_lift", "NewVisionLiftRenderer", "PriorityVisionLift"},
	{"orb", "NewOrbRenderer", "PriorityOrb"},
	{"lightning", "NewLightningRenderer", "PriorityLightning"},
	{"missile", "NewMissileRenderer", "PriorityMissile"},
	{"pulse", "NewPulseRenderer", "PriorityPulse"},
	{"ray", "NewRayRenderer", "PriorityRay"},
	{"bullet", "NewBulletRenderer", "PriorityBullet"},

	// --- Overlays ---
	{"square", "NewSquareRenderer", "PrioritySquare"},
	{"landing", "NewLandingRenderer", "PriorityLanding"},
	{"button", "NewButtonRenderer", "PriorityButton"},
	{"splash", "NewSplashRenderer", "PrioritySplash"},
	{"marker", "NewMarkerRenderer", "PriorityMarker"},

	// --- Post-Processing ---
	{"sight", "NewSightRenderer", "PrioritySight"},
	{"grayout", "NewGrayoutRenderer", "PriorityGrayout"},
	{"strobe", "NewStrobeRenderer", "PriorityStrobe"},
	{"dim", "NewDimRenderer", "PriorityDim"},

	// --- UI ---
	{"heat", "NewHeatRenderer", "PriorityHeat"},
	{"indicator", "NewIndicatorRenderer", "PriorityIndicator"},
	{"statusbar", "NewStatusBarRenderer", "PriorityStatusBar"},
	{"peer_cursor", "NewPeerCursorRenderer", "PriorityPeerCursor"},
	{"cursor", "NewCursorRenderer", "PriorityCursor"},
	{"start_screen", "NewStartScreenRenderer", "PriorityStartScreen"},

	// --- Debug ---
	{"flowfield", "NewFlowFieldDebugRenderer", "PriorityFlowField"},
	{"machine", "NewMachineRenderer", "PriorityFlowField"},
	{"pinned_state", "NewPinnedStatsRenderer", "PriorityPinnedState"},
	{"overlay", "NewOverlayRenderer", "PriorityOverlay"},
}
