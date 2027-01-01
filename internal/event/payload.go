package event

import (
	"fmt"
	"sync"
	"time"

	"github.com/lixenwraith/audio/model"
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// --- Engine ---

// --- Map ---

// MapSetupPayload configures map dimensions and entity lifecycle
type MapSetupPayload struct {
	Width         int  `toml:"width"`          // New map width in grid cells
	Height        int  `toml:"height"`         // New map height in grid cells
	ClearEntities bool `toml:"clear_entities"` // If true, destroy non-protected entities
	PreserveLoot  bool `toml:"preserve_loot"`  // Encounter transitions keep uncollected rewards
	CropOnResize  bool `toml:"crop_on_resize"` // Explicit crop behavior (false = the map apart from the viewport)
}

// ScreenResizePayload carries new terminal dimensions. Terminal cells, not viewport
// cells: the viewport is derived from these by subtracting the fixed margins, and
// recording the derived value would hide a margin change behind an identical replay.
type ScreenResizePayload struct {
	Width  int `toml:"width"`  // Terminal columns
	Height int `toml:"height"` // Terminal rows
}

// --- Audio ---

// SoundRequestPayload names the sound to play, which AudioSystem resolves where ID is zero;
// an ID is one process's own, and only a journal of an earlier build holds one. A placed
// sound sounds from its cell as the cursor this instance drives hears it, by its
// Bearing from the way to that cell alone, however far, and any sound Pitch
// semitones off its own.
type SoundRequestPayload struct {
	ID      model.SoundID `toml:"sound_id"`
	Name    string        `toml:"sound"`
	X       int           `toml:"x"`
	Y       int           `toml:"y"`
	Placed  bool          `toml:"placed"`
	Bearing bool          `toml:"bearing"`
	Pitch   float64       `toml:"pitch"`
}

// DroneRequestPayload holds the sound of a name in one of the drone slots at Level
// of its own, Pan from -1 to 1 and Pitch semitones off, for
// parameter.DroneLeaseTicks: asked again it moves there, and no Level lets it go
// at once. A placed one sounds from its cell as a placed sound does, whatever its
// Pan, and of those asking for one slot on a tick the one heard loudest holds it.
type DroneRequestPayload struct {
	Name   string  `toml:"sound"`
	Slot   uint8   `toml:"slot"`
	Level  float64 `toml:"level"`
	Pan    float64 `toml:"pan"`
	Pitch  float64 `toml:"pitch"`
	X      int     `toml:"x"`
	Y      int     `toml:"y"`
	Placed bool    `toml:"placed"`
}

type AudioMuteToggleMode uint8

const (
	MuteCycle  AudioMuteToggleMode = iota // ignore Mask, advance the rotation
	MuteToggle                            // flip the channels named in Mask
	MuteSet                               // set the mask verbatim
)

var muteToggleModeNames = [...]string{MuteCycle: "cycle", MuteToggle: "toggle", MuteSet: "set"}

// AudioMuteTogglePayload requests an audio mute-mask change
// A nil payload is equivalent to {Mode: MuteCycle}
type AudioMuteTogglePayload struct {
	Mode AudioMuteToggleMode `toml:"mode"`
	Mask uint8               `toml:"mask"` // parameter.AudioChan* bits
}

// AudioMuteChangedPayload announces the applied mask; AudioSystem is the sole emitter
type AudioMuteChangedPayload struct {
	Mask uint8 `toml:"mask"`
}

// --- Music ---

// MusicStartPayload initializes music state
type MusicStartPayload struct {
	BPM           int             `toml:"bpm"`
	Intensity     model.Intensity `toml:"intensity"`
	BeatPattern   model.PatternID `toml:"beat_pattern"`
	MelodyPattern model.PatternID `toml:"melody_pattern"`
}

// BeatPatternRequestPayload requests beat pattern transition
type BeatPatternRequestPayload struct {
	Pattern        model.PatternID `toml:"pattern"`
	TransitionTime time.Duration   `toml:"transition_time"` // 0 = default
	Quantize       bool            `toml:"quantize"`        // Wait for bar boundary
}

// MelodyNoteRequestPayload triggers immediate note
type MelodyNoteRequestPayload struct {
	Note       int                  `toml:"note"`       // MIDI note number
	Velocity   float64              `toml:"velocity"`   // 0.0-1.0
	Duration   time.Duration        `toml:"duration"`   // 0 = use instrument default
	Instrument model.InstrumentType `toml:"instrument"` // 0 = default (piano)
}

// MelodyPatternRequestPayload requests melody pattern transition
type MelodyPatternRequestPayload struct {
	Pattern        model.PatternID `toml:"pattern"`
	RootNote       int             `toml:"root_note"` // MIDI note for pattern root
	TransitionTime time.Duration   `toml:"transition_time"`
	Quantize       bool            `toml:"quantize"`
}

// MusicIntensityPayload adjusts overall music intensity
type MusicIntensityPayload struct {
	Intensity      model.Intensity `toml:"intensity"`
	TransitionTime time.Duration   `toml:"transition_time"`
}

// MusicTempoPayload adjusts BPM
type MusicTempoPayload struct {
	BPM            int           `toml:"bpm"`
	TransitionTime time.Duration `toml:"transition_time"` // Ramp duration
}

// MusicSeedPayload re-keys the musical rng: generative melody, step
// probabilities, fill selection. Seed 0 draws from wall clock.
// Emit before EventMusicStart for a reproducible run
type MusicSeedPayload struct {
	Seed int64 `toml:"seed"`
}

// MusicSwingPayload sets shuffle; 0 = straight, audio.MaxSwing = maximum
type MusicSwingPayload struct {
	Amount float64 `toml:"amount"`
}

// MusicBinauralPayload is the binaural bed asked for, a parameter.BinauralSetting
// field for field, which it converts to
type MusicBinauralPayload struct {
	Mode    parameter.BinauralMode   `toml:"mode"`
	Preset  parameter.BinauralPreset `toml:"preset"`
	Volume  uint8                    `toml:"volume"`
	Pitch   uint8                    `toml:"pitch"`
	Slowest uint8                    `toml:"slowest"`
	Fastest uint8                    `toml:"fastest"`
}

// --- Network ---

// NetworkConnectPayload signals peer connection
type NetworkConnectPayload struct {
	PeerID uint32 `toml:"peer_id"`
}

// ParticipantJoinedPayload names the roster slot a participant arriving mid-run takes:
// a crossing, as a departure is, since every instance must add the cursor at the same
// tick or their shared entity creation order diverges (D-11). Key is the participant
// key the cursor carries for its participant's return; Record is what the session holds
// of the cursor of one coming back to it, which the authority alone writes.
type ParticipantJoinedPayload struct {
	Record      *CursorRecord `toml:"record"`
	Key         string        `toml:"key,omitempty"`
	Name        string        `toml:"name,omitempty"` // the account's, attested by the site's ticket
	Holder      uint32        `toml:"holder"`
	Participant uint32        `toml:"participant"`
	Slot        uint8         `toml:"slot"`
	Bot         bool          `toml:"bot"` // a bot drives the cursor
}

// ParticipantDepartedPayload names the roster slot a departed participant held. It
// is the crossing that makes a departure shared state: a link disconnect is observed
// only by a direct neighbor and at a moment of that neighbor's own choosing, so the
// removal has to travel as an artifact with an apply tick, like any other outcome
// every instance must reach together.
type ParticipantDepartedPayload struct {
	// Dismissed removes the cursor for good, as the host's drop, a holder's seat drop
	// and an expired or yielded Wraith do. Any other departure turns the cursor
	// Wraith, to wait for the participant's return. Shed marks a dismissal the host
	// made to keep its tick, which every participant and the dropped one are told;
	// Dropped the host's drop, whose key the session keeps out from then on.
	Dismissed   bool   `toml:"dismissed"`
	Shed        bool   `toml:"shed"`
	Dropped     bool   `toml:"dropped"`
	Participant uint32 `toml:"participant"`
	Slot        uint8  `toml:"slot"`
}

// PlayoutLeadPayload carries the ticks this instance stamps its own crossings with.
// Journaled, because a measurement is not something a reproduction can re-derive.
type PlayoutLeadPayload struct {
	Ticks uint64 `toml:"ticks"`
}

// SessionStatePayload is the session a world's simulation reads, and its badge
// (engine.SessionState).
type SessionStatePayload struct {
	Live        bool   `toml:"live"`
	Participant uint32 `toml:"participant"`
	Authority   uint32 `toml:"authority"`
	SeatsOnly   bool   `toml:"seats_only"`
	Peers       uint32 `toml:"peers"`
	Superseding bool   `toml:"superseding"`
	Bot         bool   `toml:"bot"`
	Link        string `toml:"link"`
}

// NetworkDisconnectPayload signals peer disconnection
type NetworkDisconnectPayload struct {
	PeerID uint32 `toml:"peer_id"`
}

// --- Meta ---

// GameResetPayload requests a game restart; Purge additionally clears operator
// session state, and Wait holds the new game until its player's first press
type GameResetPayload struct {
	Purge bool `toml:"purge"`
	Wait  bool `toml:"wait"`
}

// CursorDefeatStatePayload carries one owner's combined heat/energy state.
type CursorDefeatStatePayload struct {
	Entity       core.Entity `toml:"entity"`
	Defeated     bool        `toml:"defeated"`
	ProducedTick uint64      `toml:"produced_tick"`
}

// CursorCrushedPayload names the cursor scrolling rock pressed against the left edge
type CursorCrushedPayload struct {
	Entity core.Entity `toml:"entity"`
}

// SightPayload is how a map shows: Dark leaves of it what the light the cursor this
// instance drives carries falls on, Lit lays that light over it whole, and Trail
// draws the cells the cursor walked. The carried light, in percent: Dim of its
// brightness is gone, out at 100, Shrink of its reach, and it flows Focus of the
// way into a wedge ahead of a walking cursor.
type SightPayload struct {
	Dark   bool `toml:"dark"`
	Lit    bool `toml:"lit"`
	Trail  bool `toml:"trail"`
	Dim    int  `toml:"dim"`
	Shrink int  `toml:"shrink"`
	Focus  int  `toml:"focus"`
}

// SightReachedPayload names a data species the carried light has come to fall on,
// SightCatch of it on a cell of its body: its header, its species and the
// header's cell
type SightReachedPayload struct {
	Entity  core.Entity           `toml:"entity"`
	Species component.SpeciesType `toml:"species"`
	X       int                   `toml:"x"`
	Y       int                   `toml:"y"`
}

// VisionRequestPayload shows the image at Path in a circle about a cell. It opens
// from the middle over InMs, stands HoldMs and burns away over OutMs; a time left
// zero is skipped. It changes no simulation: a wave that kills is sent beside it.
type VisionRequestPayload struct {
	Path   string    `toml:"path"` // Name below a config root's image/
	X      int       `toml:"x"`
	Y      int       `toml:"y"`
	Radius float64   `toml:"radius"` // columns; 0 = the largest circle the view holds about the cell
	InMs   int64     `toml:"in_ms"`
	HoldMs int64     `toml:"hold_ms"`
	OutMs  int64     `toml:"out_ms"`
	Tint   color.RGB `toml:"tint"` // its rim's and its fronts' light; zero = the image's own
}

// CursorScopePayload scopes local effects to an owned cursor, or all local cursors
// when zero. Shared FSM emissions need this scope to preserve D-6.
type CursorScopePayload struct {
	Entity core.Entity `toml:"entity"`
}

// DrainDefeatedPayload names the shared cursor whose player domain produced one
// personal drain defeat. When a shared threshold is crossed, this is the causal
// election key that selects exactly one player-domain continuation.
type DrainDefeatedPayload struct {
	Entity core.Entity `toml:"entity"`
}

// MetaStatusMessagePayload is a message for the status bar, ranked and shown for as
// long as its kind says (parameter.StatusKinds): a notice unless it names another.
type MetaStatusMessagePayload struct {
	Message string               `toml:"message"`
	Kind    parameter.StatusKind `toml:"kind"`
}

// MetaSystemCommandPayload contains commands to the systems (currently only enable/disable functionality)
type MetaSystemCommandPayload struct {
	SystemName string `toml:"system_name"`
	Enabled    bool   `toml:"enabled"`
}

// GamePausePayload carries the new pause state
type GamePausePayload struct {
	Paused bool `toml:"paused"`
}

// GameSpeedPayload carries a time scale as an exact rational;
// a non-positive Num or Den selects real time
type GameSpeedPayload struct {
	Num int64 `toml:"num"`
	Den int64 `toml:"den"`
}

// SessionAnnouncePayload is what a session's server tells everyone in it: one line,
// which its reader holds to parameter.SessionAnnounceMax.
type SessionAnnouncePayload struct {
	Text string `toml:"text"`
}

// GameStepPayload arms a debug step: Ticks > 0 advances that many game ticks
// while paused, otherwise Mode selects a run-until condition
type GameStepPayload struct {
	Mode   string `toml:"mode"`   // "", "fsm", "event"
	Region string `toml:"region"` // fsm: "" matches any region
	Event  string `toml:"event"`  // event: event name
	Ticks  int64  `toml:"ticks"`
	Num    int64  `toml:"num"` // run rate; 0 keeps the current rate
	Den    int64  `toml:"den"`
	Pause  bool   `toml:"pause"` // pause when the condition trips
	Off    bool   `toml:"off"`   // disarm any pending request
}

// --- FSM ---

// Region operations carried by FSMRegionPayload
const (
	RegionList      = "list"
	RegionSpawn     = "spawn"
	RegionPause     = "pause"
	RegionResume    = "resume"
	RegionTerminate = "terminate"
)

// FSMRegionPayload requests an FSM region operation; State applies to spawn only
type FSMRegionPayload struct {
	Op     string `toml:"op"`
	Region string `toml:"region"`
	State  string `toml:"state,omitempty"`
}

// FSMTransitionPayload is one transition the authority's FSM took, committed and
// applied at one tick on every instance (D-20). Owner and Index name it in the
// graph every instance shares; Vars are the fields its trigger captured.
type FSMTransitionPayload struct {
	Vars    []FSMVar  `toml:"vars,omitempty"`
	Region  string    `toml:"region"`
	Owner   int       `toml:"owner"`
	Index   int       `toml:"index"`
	Trigger EventType `toml:"trigger,omitempty"`
	// Then is the chain of unguarded Tick hops the authority folded into this
	// crossing, each taken after the one before it at the committed tick.
	Then []FSMHop `toml:"then,omitempty"`
}

// FSMTransitionRequestPayload asks the authority for one transition a local event
// triggered where its player plays (D-20): the asker judged its guard, and the
// authority takes it only as Machine.Grant allows. Trigger is that event, and Vars
// the fields it captured there.
type FSMTransitionRequestPayload struct {
	Vars    []FSMVar  `toml:"vars,omitempty"`
	Region  string    `toml:"region"`
	Owner   int       `toml:"owner"`
	Index   int       `toml:"index"`
	Trigger EventType `toml:"trigger"`
}

// FSMHop is one transition of a folded chain: the state owning it and its index.
type FSMHop struct {
	Owner int `toml:"owner"`
	Index int `toml:"index"`
}

// FSMVar is one FSM variable a transition sets.
type FSMVar struct {
	Name  string `toml:"name"`
	Value int64  `toml:"value"`
}

// --- Nugget ---

// NuggetCollectedPayload signals successful personal nugget collection.
type NuggetCollectedPayload struct {
	Entity core.Entity `toml:"entity"`
}

// NuggetDestroyedPayload signals external destruction of a personal nugget.
type NuggetDestroyedPayload struct {
	Entity core.Entity `toml:"entity"`
}

// NuggetJumpRequestPayload names the cursor jumping to the active nugget.
type NuggetJumpRequestPayload struct {
	Entity core.Entity `toml:"entity"`
}

// --- Gold ---

// GoldSpawnRequestPayload says how to lay a sequence: with a maze's cell size, along
// the middles of the blocks it left open, bending with its corridors; with none, on
// a free row
type GoldSpawnRequestPayload struct {
	CellWidth  int `toml:"cell_width"`
	CellHeight int `toml:"cell_height"`
}

// GoldSpawnedPayload provides information about the spawned gold sequence
type GoldSpawnedPayload struct {
	HeaderEntity core.Entity   `toml:"header_entity"`
	Length       int           `toml:"length"`
	Duration     time.Duration `toml:"duration"`
}

// GoldCompletionPayload identifies which gold sequence ended and who earned it. A
// completion is raised once for each cursor that typed or picked up any of it,
// Entity naming that cursor; it is 0 on a timeout or a destruction.
type GoldCompletionPayload struct {
	HeaderEntity core.Entity `toml:"header_entity"`
	Entity       core.Entity `toml:"entity"`
}

// GoldJumpRequestPayload names the cursor jumping to the active gold sequence.
type GoldJumpRequestPayload struct {
	Entity core.Entity `toml:"entity"`
}

// GoldPickupPayload is one tick of a cursor's pickup: Work off the time left of
// each member of the sequence it names, which its owner split among them
type GoldPickupPayload struct {
	Members      []core.Entity `toml:"members"`
	HeaderEntity core.Entity   `toml:"header_entity"`
	Entity       core.Entity   `toml:"entity"` // the cursor covering them
	Work         time.Duration `toml:"work"`
}

// --- Splash ---

// SplashTimerRequestPayload places a countdown beside its anchor, a composite header
// or an omen's reach, or without one beside its origin cell, one countdown to each.
// A large countdown that finds no clear slot takes the small face.
type SplashTimerRequestPayload struct {
	AnchorEntity core.Entity            `toml:"anchor_entity"`
	Color        color.RGB              `toml:"color"`
	Font         component.SplashFont   `toml:"font"`
	OriginX      int                    `toml:"origin_x"`
	OriginY      int                    `toml:"origin_y"`
	MarginLeft   int                    `toml:"margin_left"`
	MarginRight  int                    `toml:"margin_right"`
	MarginTop    int                    `toml:"margin_top"`
	MarginBottom int                    `toml:"margin_bottom"`
	Duration     time.Duration          `toml:"duration"`
	Effect       component.SplashEffect `toml:"effect"`
}

// SplashTimerCancelPayload cancels countdown timer of an anchor
type SplashTimerCancelPayload struct {
	AnchorEntity core.Entity `toml:"anchor_entity"`
}

// SplashTimerFlashPayload flashes the pickup countdown of an anchor until the next
// tick, faster the more of what it waits on is Done, 0 to 1
type SplashTimerFlashPayload struct {
	AnchorEntity core.Entity `toml:"anchor_entity"`
	Done         float64     `toml:"done"`
}

// SplashTextPayload writes text at its origin cell, the top left of its first glyph,
// in place of the text standing there; empty text clears it. A zero color is the
// splash white, and a duration past zero ends the text on its own.
type SplashTextPayload struct {
	Text     string               `toml:"text"`
	Font     component.SplashFont `toml:"font"`
	Color    color.RGB            `toml:"color"`
	OriginX  int                  `toml:"origin_x"`
	OriginY  int                  `toml:"origin_y"`
	Duration time.Duration        `toml:"duration"`
}

// --- Glyph ---

// GlyphLinePayload lays a line of glyphs from a cell, left to right, as the corpus's
// lines are laid: cropped at the map's right edge, dropped whole where it meets a
// wall, rock or an entity. Scenery makes it part of the map, which nothing types or
// deletes; type and level default to dark green. Accent is a mark, taking no cell,
// that Text brackets the runes it calls out with: those are laid bright white.
type GlyphLinePayload struct {
	Text    string               `toml:"text"`
	Accent  string               `toml:"accent"`
	X       int                  `toml:"x"`
	Y       int                  `toml:"y"`
	Type    component.GlyphType  `toml:"type"`
	Level   component.GlyphLevel `toml:"level"`
	Scenery bool                 `toml:"scenery"`
}

// GlyphClearPayload removes the glyphs standing in a rectangle, from its top left
// cell, at once and without an effect; an empty rectangle is the whole map. A gold
// member is a shared composite's and stays.
type GlyphClearPayload struct {
	X      int `toml:"x"`
	Y      int `toml:"y"`
	Width  int `toml:"width"`
	Height int `toml:"height"`
}

// GlyphCell is one glyph as a yank reads it and a put lays it: its cell, rune,
// color and level
type GlyphCell struct {
	X     int                  `toml:"x"`
	Y     int                  `toml:"y"`
	Rune  rune                 `toml:"rune"`
	Type  component.GlyphType  `toml:"type"`
	Level component.GlyphLevel `toml:"level"`
}

// Drawable reports a cell whose rune, color and level a glyph can hold
func (c *GlyphCell) Drawable() bool {
	return component.GlyphRune(c.Rune) && c.Type >= 0 && int(c.Type) < len(component.GlyphTypeNames) &&
		c.Level >= 0 && int(c.Level) < len(component.GlyphLevelNames)
}

// GlyphPutPayload lays glyphs cell by cell, each as it was yanked or deleted; a cell
// off the map, or one a wall, rock or a glyph holds, is passed over
type GlyphPutPayload struct {
	Cells []GlyphCell `toml:"cells"`
}

// --- Energy ---

// EnergyAddPayload contains energy delta
type EnergyAddPayload struct {
	Entity     core.Entity               `toml:"entity"`
	Delta      int                       `toml:"delta"`      // Magnitude; the delta class supplies direction
	Percentage bool                      `toml:"percentage"` // Delta is a percentage of current energy magnitude
	Type       component.EnergyDeltaType `toml:"type"`
}

// EnergySetPayload sets a cursor's energy to Value, or with Flip to the negation of
// what it holds. Weapons grants a charge of every weapon after the set, and Charges
// above 0 sets Weapon's, so a polarity crossing the set causes strips the old first.
type EnergySetPayload struct {
	Entity  core.Entity          `toml:"entity"`
	Value   int                  `toml:"value"`
	Flip    bool                 `toml:"flip"`
	Weapons bool                 `toml:"weapons"`
	Weapon  component.WeaponType `toml:"weapon"`
	Charges int                  `toml:"charges"`
}

// EnergyCrossedZeroPayload names the cursor whose energy changed sign
type EnergyCrossedZeroPayload struct {
	Entity core.Entity `toml:"entity"`
}

// EnergyGlyphConsumedPayload contains glyph data for centralized energy calculation
type EnergyGlyphConsumedPayload struct {
	Entity core.Entity          `toml:"entity"`
	Type   component.GlyphType  `toml:"type"`
	Level  component.GlyphLevel `toml:"level"`
}

// EnergyBlinkPayload triggers visual blink state
type EnergyBlinkPayload struct {
	Entity core.Entity `toml:"entity"`
	Type   int         `toml:"type"`  // 0=error, 1=blue, 2=green, 3=red, 4=gold
	Level  int         `toml:"level"` // 0=dark, 1=normal, 2=bright
}

// EnergyBlinkStopPayload names the cursor whose blink clears
type EnergyBlinkStopPayload struct {
	Entity core.Entity `toml:"entity"`
}

// --- Shield ----

// ShieldActivatePayload names the cursor whose shield comes up
type ShieldActivatePayload struct {
	Entity core.Entity `toml:"entity"`
}

// ShieldDeactivatePayload names the cursor whose shield drops
type ShieldDeactivatePayload struct {
	Entity core.Entity `toml:"entity"`
}

// ShieldDrainRequestPayload contains energy drain amount from external sources
type ShieldDrainRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Value  int         `toml:"value"`
}

// --- Weapon ---

// WeaponAddRequestPayload adds a weapon to cursor
type WeaponAddRequestPayload struct {
	Entity core.Entity          `toml:"entity"`
	Weapon component.WeaponType `toml:"weapon"`
}

// WeaponRemoveRequestPayload takes one kind from a cursor, the innate gun included
type WeaponRemoveRequestPayload struct {
	Entity core.Entity          `toml:"entity"`
	Weapon component.WeaponType `toml:"weapon"`
}

// WeaponSetRequestPayload sets one kind's charges on a cursor, capped at what the
// kind holds; 0 or less takes it, the innate gun included
type WeaponSetRequestPayload struct {
	Entity  core.Entity          `toml:"entity"`
	Weapon  component.WeaponType `toml:"weapon"`
	Charges int                  `toml:"charges"`
}

// WeaponFireRequestPayload names the cursor firing main and its ready loadout
type WeaponFireRequestPayload struct {
	Entity core.Entity `toml:"entity"`
}

// GunAimRequestPayload is the cardinals the gun fires along, component.TracerDirection
// bits (right 1, left 2, down 4, up 8); zero restores the gun's own four. A path
// replaces them: the gun's levels in order, up to parameter.GunPathMax, a gun of n
// charges firing level n; an empty one takes the gun off its path.
type GunAimRequestPayload struct {
	Directions component.TracerDirection `toml:"directions"`
	Path       []component.GunLevel      `toml:"path"`
}

// MountRequestPayload puts one weapon on a Shared host, replacing any it carried.
// Zero interval, range and width take the weapon's hosted defaults; zero muzzle fires
// from the host cell. A ray's Lane (1-8, vmath.Octants) fixes its direction, 0 aims,
// and its Width is columns across on screen. Energy and Heat are what a hit costs a
// cursor, and Pulse shapes a pulse kind's pulse, each zero field taking the kind's.
type MountRequestPayload struct {
	Host       core.Entity          `toml:"host"`
	Weapon     component.WeaponType `toml:"weapon"`
	IntervalMs int                  `toml:"interval_ms"`
	SpreadMs   int                  `toml:"spread_ms"` // each host's interval is drawn this far either side
	Range      int                  `toml:"range"`
	Muzzle     float64              `toml:"muzzle"`
	Lane       int                  `toml:"lane"`
	Width      int                  `toml:"width"`
	Energy     int                  `toml:"energy"`
	Heat       int                  `toml:"heat"`
	Pulse      MountPulse           `toml:"pulse"`
}

// MountPulse is a mount's PulseSpec as a scenario writes it, in milliseconds
type MountPulse struct {
	Radius        float64                    `toml:"radius"`
	DurationMs    int                        `toml:"duration_ms"`
	Sustained     bool                       `toml:"sustained"`
	GrowMs        int                        `toml:"grow_ms"`
	HitIntervalMs int                        `toml:"hit_interval_ms"`
	Style         component.PulseStyle       `toml:"style"`
	Attack        component.CombatAttackType `toml:"attack"`
	Charged       bool                       `toml:"charged"`
}

// FireSpecialRequestPayload names the cursor firing its special
type FireSpecialRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Repeat bool        `toml:"repeat"` // auto-fire's or a held button's, where false is a press
}

// --- Heat ---

// HeatAddRequestPayload contains heat delta
type HeatAddRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Delta  int         `toml:"delta"`
	// Drain is what the hit drains through a shield: a hit's heat past zero is owed
	// as energy at this rate to its Delta (gameplay.md §5). Zero for heat no hit takes.
	Drain int `toml:"drain,omitempty"`
}

// HeatSetRequestPayload contains absolute heat value
type HeatSetRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Value  int         `toml:"value"`
}

type HeatSpendRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Amount int         `toml:"amount"`
}

// HeatBurstPayload names the cursor whose ember lit, or burnt its heat out
type HeatBurstPayload struct {
	Entity core.Entity `toml:"entity"`
}

// --- Boost ---

// BoostActivatePayload lights one boost kind on a cursor for Duration, the kind's
// own when zero. A surge is set to it; any other kind starts over.
type BoostActivatePayload struct {
	Entity   core.Entity         `toml:"entity"`
	Kind     component.BoostKind `toml:"kind"`
	Duration time.Duration       `toml:"duration"`
}

// BoostDeactivatePayload names the cursor one of whose boosts ends
type BoostDeactivatePayload struct {
	Entity core.Entity         `toml:"entity"`
	Kind   component.BoostKind `toml:"kind"`
}

// BoostExtendPayload adds Duration to a kind a cursor has lit
type BoostExtendPayload struct {
	Entity   core.Entity         `toml:"entity"`
	Kind     component.BoostKind `toml:"kind"`
	Duration time.Duration       `toml:"duration"`
}

// BoostRewardPayload names the cursor earning a surge
type BoostRewardPayload struct {
	Entity core.Entity `toml:"entity"`
}

// BoostTunePayload retunes one boost kind for the cursors this instance simulates,
// from its next grant on: what a grant lights it for, the multiple a scaling kind
// gives and the families it gives it to. A zero field keeps the kind's own.
type BoostTunePayload struct {
	Kind       component.BoostKind        `toml:"kind"`
	DurationMs int64                      `toml:"duration_ms"`
	Scale      int                        `toml:"scale"`
	Attacks    component.CombatAttackMask `toml:"attacks"`
}

// --- Typing ---

// CharacterTypedPayload captures keypress and cursor state when character is typed
type CharacterTypedPayload struct {
	Entity core.Entity `toml:"entity"`
	Char   rune        `toml:"char"`
	X      int         `toml:"x"`
	Y      int         `toml:"y"`
}

// CharacterTypedPayloadPool reduces GC pressure during high-frequency typing
var CharacterTypedPayloadPool = sync.Pool{
	New: func() any { return &CharacterTypedPayload{} },
}

// KeyCapturePayload names the keys to capture, empty to release them. Entity scopes it
// to the instance driving that cursor, every instance when zero; Modes to the play
// modes it holds in, every one when unset. Idle leaves a key to an operator, prefix
// or label pending, as a find's or a macro's, and drops a lone count; Releases asks
// a console keyboard for releases too, switching it raw while the capture holds.
type KeyCapturePayload struct {
	Keys     string        `toml:"keys"`
	Entity   core.Entity   `toml:"entity"`
	Modes    core.ModeMask `toml:"modes"`
	Idle     bool          `toml:"idle"`
	Releases bool          `toml:"releases"`
}

// InputSource says what made an input. Every press is released: by its own release
// where the source reports one, at once where it reports presses alone.
type InputSource uint8

const (
	InputKey          InputSource = iota
	InputPointer                  // the left button
	InputPointerRight             // the right button
	InputWheelUp                  // a wheel notch, released as it presses
	InputWheelDown                // a wheel notch, released as it presses
	InputTouch                    // a finger, on a host that reports one
)

var inputSourceNames = [...]string{
	InputKey:          "key",
	InputPointer:      "pointer",
	InputPointerRight: "pointer_right",
	InputWheelUp:      "wheel_up",
	InputWheelDown:    "wheel_down",
	InputTouch:        "touch",
}

// InputPayload names the roster slot that pressed or released a captured key, the key,
// what made the input, and the tick it was made at: engine.ticks on the instance
// that made it, which a scenario judges timing by however late it applies. Lost
// marks a release no player made: the press was a tap, or play took the hold away.
type InputPayload struct {
	Slot   uint8       `toml:"slot"`
	Key    string      `toml:"key"`
	Source InputSource `toml:"source"`
	Tick   uint64      `toml:"tick"`
	Lost   bool        `toml:"lost"`
}

// BoundTick keeps a crossed input's tick to the ones its crossing could have left at:
// before the tick it applies at, and within the longest lead and latest commit of it
func (p *InputPayload) BoundTick(applyTick uint64) {
	latest := max(applyTick, 1) - 1
	p.Tick = min(max(p.Tick, latest-min(latest, parameter.NetworkApplyHorizonTicks)), latest)
}

// InputReportPayload says what a roster slot's keyboard reports while keys are
// captured: releases, or presses alone, each a tap released as it is pressed
type InputReportPayload struct {
	Slot     uint8 `toml:"slot"`
	Releases bool  `toml:"releases"`
}

// DeleteRangeType defines the scope of deletion
type DeleteRangeType int

const (
	DeleteRangeChar DeleteRangeType = iota
	DeleteRangeLine
	DeleteRangeBlock // the columns between its ends on every row, as Visual's bounds
)

var deleteRangeNames = [...]string{DeleteRangeChar: "char", DeleteRangeLine: "line", DeleteRangeBlock: "block"}

// DeleteRequestPayload contains coordinates for deletion
type DeleteRequestPayload struct {
	RangeType DeleteRangeType `toml:"range_type"`
	StartX    int             `toml:"start_x"`
	EndX      int             `toml:"end_x"`
	StartY    int             `toml:"start_y"`
	EndY      int             `toml:"end_y"`
}

// Covers reports whether the range takes cell (x, y), its ends in either order: a
// line range every cell of its rows, a block the columns between its ends on each,
// a char range those on its first and last rows alone
func (p *DeleteRequestPayload) Covers(x, y int) bool {
	sx, sy, ex, ey := p.StartX, p.StartY, p.EndX, p.EndY
	if sy > ey || sy == ey && sx > ex {
		sx, sy, ex, ey = ex, ey, sx, sy
	}
	switch {
	case y < sy || y > ey:
		return false
	case p.RangeType == DeleteRangeLine:
		return true
	case p.RangeType == DeleteRangeBlock:
		return x >= min(sx, ex) && x <= max(sx, ex)
	}
	return (y != sy || x >= sx) && (y != ey || x <= ex)
}

// GlyphReplaceRequestPayload retypes the glyphs of row Y from X on as Text's runes, a
// cell each, a space leaving its cell as it is: the glyph each cell draws
type GlyphReplaceRequestPayload struct {
	X    int    `toml:"x"`
	Y    int    `toml:"y"`
	Text string `toml:"text"`
}

// --- Materialize ---

// MaterializeRequestPayload starts a materialize over a body's footprint with its
// header on X, Y: Footprint when it is a body, else the species' own, else one cell
type MaterializeRequestPayload struct {
	X          int                   `toml:"x"`
	Y          int                   `toml:"y"`
	Footprint  vmath.Footprint       `toml:"footprint"`
	Type       component.SpawnType   `toml:"type"`
	Species    component.SpeciesType `toml:"species"`     // the species its end lands; SpeciesNone lands nothing
	HP         int                   `toml:"hp"`          // what that species lands with; 0 = its default
	Color      color.RGB             `toml:"color"`       // what it draws in; zero = its style's
	DurationMs int64                 `toml:"duration_ms"` // 0 = its style's
}

// MaterializeCompletedPayload is a materialize that ended, at its header cell; the
// species it carried lands by its own request (SpeciesLandRequestPayload)
type MaterializeCompletedPayload struct {
	X    int                 `toml:"x"`
	Y    int                 `toml:"y"`
	Type component.SpawnType `toml:"type"`
}

// --- Flash ---

// FlashRequestPayload contains parameters for destruction flash effect
type FlashRequestPayload struct {
	X    int  `toml:"x"`
	Y    int  `toml:"y"`
	Char rune `toml:"char"`
}

// --- Explosion ---

// ExplosionType differentiates local presentation palettes.
type ExplosionType uint8

const (
	ExplosionTypeDust     ExplosionType = iota // Cyan palette
	ExplosionTypeMissile                       // Visual only, warm palette
	ExplosionTypeEye                           // Self-destruct explosion with character noise
	ExplosionTypeFireball                      // Loot whose life ran out, in its own colors
	ExplosionTypeCount
)

// ExplosionSpec is one explosion type: the name a document calls it by, how long it
// lasts when its request does not say, and whether one near another of its type joins
// it, which starts that over
type ExplosionSpec struct {
	Name     string
	Duration time.Duration
	Joins    bool
}

// ExplosionSpecs is indexed by ExplosionType
var ExplosionSpecs = [ExplosionTypeCount]ExplosionSpec{
	ExplosionTypeDust:     {Name: "dust", Duration: parameter.ExplosionFieldDuration, Joins: true},
	ExplosionTypeMissile:  {Name: "missile", Duration: parameter.ExplosionFieldDuration, Joins: true},
	ExplosionTypeEye:      {Name: "eye", Duration: parameter.ExplosionFieldDuration, Joins: true},
	ExplosionTypeFireball: {Name: "fireball", Duration: parameter.FireballDuration},
}

// ExplosionRequestPayload requires explicit attack data for the D-3 explosion.
// CrossingID seeds derived hits independently of each receiver's timing.
type ExplosionRequestPayload struct {
	CrossingID
	Entity core.Entity                `toml:"entity"` // Owner cursor, credited for damage
	X      int                        `toml:"x"`
	Y      int                        `toml:"y"`
	Radius float64                    `toml:"radius"` // 0 = ExplosionFieldRadius
	Attack component.CombatAttackType `toml:"attack"`
	// Charged says the weapon was at its charge cap, so a profile's Charged chain fires
	Charged bool `toml:"charged,omitempty"`
	// Scale multiplies the damage of every hit the explosion lands; zero is one
	Scale uint8 `toml:"scale,omitempty"`
}

// ExplosionBatchRequestPayload describes one combat artifact made of several
// centers sharing geometry and combat family. Pooled: the consumer releases it.
// Producers truncate Centers at parameter.ExplosionCenterCap, so a map-wide
// detonation cannot flood the event queue, and a receiver takes no more.
type ExplosionBatchRequestPayload struct {
	CrossingID
	Centers []ExplosionCenterEntry
	Entity  core.Entity
	Radius  float64
	Attack  component.CombatAttackType
	Scale   uint8 // Damage multiplier; zero is one
}

// ExplosionVisualRequestPayload is player-domain presentation for one center. A
// fireball cools from white through Color to Glow, a drop's look; zero is its type's.
type ExplosionVisualRequestPayload struct {
	X        int           `toml:"x"`
	Y        int           `toml:"y"`
	Radius   float64       `toml:"radius"`
	Duration time.Duration `toml:"duration"`
	Type     ExplosionType `toml:"type"`
	Color    color.RGB     `toml:"color"`
	Glow     color.RGB     `toml:"glow"`
}

// ExplosionVisualBatchRequestPayload is player-domain presentation for a group
// of centers. It is not pooled: the local queue owns the producer's slice copy.
type ExplosionVisualBatchRequestPayload struct {
	Centers  []ExplosionCenterEntry
	Radius   float64
	Duration time.Duration
	Type     ExplosionType
}

// --- Particle ---

// ParticleSpawnPayload contains parameters to spawn one behavior-selected particle.
type ParticleSpawnPayload struct {
	Behavior      component.ParticleBehavior `toml:"behavior"`
	X             int                        `toml:"x"`
	Y             int                        `toml:"y"`
	Char          rune                       `toml:"char"`
	Level         component.GlyphLevel       `toml:"level"`           // Dust lifetime and color; falling behaviors ignore it
	SkipStartCell bool                       `toml:"skip_start_cell"` // True: particle skips interaction at spawn position
}

// Fault holds the cell to one some map has, counted either way from an origin
func (p *ParticleSpawnPayload) Fault() string {
	const w, h = parameter.MaxMapWidth, parameter.MaxMapHeight
	if p.X <= -w || p.X >= w || p.Y <= -h || p.Y >= h {
		return fmt.Sprintf("cell %d, %d is off every map", p.X, p.Y)
	}
	return ""
}

// ParticleWavePayload selects the behavior of a particle wave across the map, or across
// one button's columns when Button names its place in the row
type ParticleWavePayload struct {
	Behavior component.ParticleBehavior `toml:"behavior"`
	Button   int                        `toml:"button"`
}

// ParticleVortexPayload selects the behavior glyphs turn into and the vortex holds, the
// button it circles, by its place in the row, and for how long before it lets go
type ParticleVortexPayload struct {
	Behavior   component.ParticleBehavior `toml:"behavior"`
	Button     int                        `toml:"button"`
	DurationMs int64                      `toml:"duration_ms"`
}

// --- Death ---

// DeathRequestPayload asks for the death of entities of one domain, each leaving
// Effect; Behavior is the particle a DeathParticle makes of each glyph
type DeathRequestPayload struct {
	Entities []core.Entity              `toml:"entities"`
	Effect   component.DeathEffect      `toml:"effect"`
	Behavior component.ParticleBehavior `toml:"behavior"`
}

// --- Composite ---

// CompositeMemberDestroyedPayload signals a composite member was typed, or lost
// some other way its owner found
type CompositeMemberDestroyedPayload struct {
	HeaderEntity core.Entity `toml:"header_entity"`
	MemberEntity core.Entity `toml:"member_entity"`
	Entity       core.Entity `toml:"entity"` // Cursor that typed it; 0 for non-typed loss
	Char         rune        `toml:"char"`
}

// CompositeIntegrityBreachPayload notifies owner system of unexpected member loss
type CompositeIntegrityBreachPayload struct {
	HeaderEntity   core.Entity        `toml:"header_entity"`
	Behavior       component.Behavior `toml:"behavior"`
	LostCount      int                `toml:"lost_count"`
	RemainingCount int                `toml:"remaining_count"`
}

// CompositeDestroyRequestPayload asks CompositeSystem to destroy a composite, its
// members leaving Effect
type CompositeDestroyRequestPayload struct {
	HeaderEntity core.Entity           `toml:"header_entity"`
	Effect       component.DeathEffect `toml:"effect"`
}

// --- Cursor ---

// CursorStatePayload carries owner-authored Shared values (D-13), each cell omitted
// while zero, so a sync is the size of what is set. Shield and combat values are
// cursor fields, never private player entity handles; durations are ns.
type CursorStatePayload struct {
	WeaponCharges  []int   `toml:"weapon_charges,omitempty"`
	WeaponCooldown []int64 `toml:"weapon_cooldown,omitempty"`
	BoostRemaining []int64 `toml:"boost_remaining,omitempty"` // by component.BoostKind
	BoostTotal     []int64 `toml:"boost_total,omitempty"`

	Entity core.Entity `toml:"entity,omitempty"` // shared, so both instances name the same one
	Seq    uint64      `toml:"seq,omitempty"`    // owner's sync counter; a reordered packet is dropped

	Energy   int64 `toml:"energy,omitempty"`
	Heat     int   `toml:"heat,omitempty"`
	Overheat int   `toml:"overheat,omitempty"`
	Burst    int   `toml:"burst,omitempty"`

	ShieldRadius float64 `toml:"shield_radius,omitempty"`

	MainFireCooldown int64 `toml:"main_fire_cooldown,omitempty"`

	HitPoints           int                                     `toml:"hit_points,omitempty"`
	DamageImmunity      int64                                   `toml:"damage_immunity,omitempty"`
	DamageImmunitySpent [component.CombatAttackTypeCount]uint32 `toml:"damage_immunity_spent,omitempty"` // by component.CombatAttackType

	BoostScaled component.CombatAttackMask `toml:"boost_scaled,omitempty"`

	ShieldColor  color.RGB `toml:"shield_color,omitempty"`
	Slot         uint8     `toml:"slot,omitempty"`
	BoostScale   uint8     `toml:"boost_scale,omitempty"`
	EmberActive  bool      `toml:"ember_active,omitempty"`
	ShieldActive bool      `toml:"shield_active,omitempty"`
}

// CursorSpawnRequestPayload asks for a cursor entity
// X and Y count from Origin; Auto overrides Slot with the lowest free index. A request
// for a slot its participant's own Wraith holds takes the Wraith back, at its cell
// and with Record over the template where the game it names is still the one played.
type CursorSpawnRequestPayload struct {
	Record  *CursorRecord `toml:"record"`
	Key     string        `toml:"key,omitempty"`  // the participant key its participant returns with
	Name    string        `toml:"name,omitempty"` // the account's name, attested; empty keeps the slot's label
	Holder  uint32        `toml:"holder"`
	X       int           `toml:"x"`
	Y       int           `toml:"y"`
	Heat    int           `toml:"heat"`
	Energy  int           `toml:"energy"`
	Slot    uint8         `toml:"slot"`
	Control uint8         `toml:"control"` // component.ControlKind
	PeerID  uint32        `toml:"peer_id"` // Remote owner when Control is ControlRemote
	Auto    bool          `toml:"auto"`
	Bot     bool          `toml:"bot"` // a bot drives the cursor
	Origin  MapAnchor     `toml:"origin"`
}

// SetOrigin keeps the anchor for the cursor system, which places every arrival as
// the boot's request placed its cursor, on whatever map stands then
func (p *CursorSpawnRequestPayload) SetOrigin(a MapAnchor) { p.Origin = a }

// CursorRecord is what a player comes back to its Wraith with: the energy, heat, health
// and loadout the last sync the session committed of its cursor held, and the game that
// was in (Stamp.Run). A reset starts another game, which takes none of it.
type CursorRecord struct {
	Charges   []int  `toml:"charges"`
	Run       uint64 `toml:"run"`
	Energy    int64  `toml:"energy"`
	Heat      int    `toml:"heat"`
	HitPoints int    `toml:"hit_points"`
}

// CursorArmRequestPayload sets heat, energy and the ember on the cursor this instance
// drives: the configured starting resources at a join, or a scenario's own values. It
// is local by design: these are D-13 owner-authored state after the shared cursor has
// been created.
type CursorArmRequestPayload struct {
	Heat   int  `toml:"heat"`
	Energy int  `toml:"energy"`
	Ember  bool `toml:"ember"`
}

// CursorSpawnedPayload announces a created cursor
type CursorSpawnedPayload struct {
	Entity core.Entity `toml:"entity"`
	X      int         `toml:"x"`
	Y      int         `toml:"y"`
	Slot   uint8       `toml:"slot"`
}

// CursorDespawnRequestPayload selects cursors to destroy
// All wins over Entity, which wins over Slot
type CursorDespawnRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Slot   uint8       `toml:"slot"`
	All    bool        `toml:"all"`
}

// CursorDespawnedPayload announces a cursor leaving play. A Wraith keeps its entity,
// so Entity names a destroyed cursor or one that holds nothing but its slot.
type CursorDespawnedPayload struct {
	Entity core.Entity `toml:"entity"`
	Slot   uint8       `toml:"slot"`
}

// CursorWraithRequestPayload names the slot whose cursor turns Wraith: its
// participant left, and the cursor waits where it stood for it to come back.
type CursorWraithRequestPayload struct {
	Slot uint8 `toml:"slot"`
}

// CursorRespawnRequestPayload names the slot whose cursor is equipped again as a
// new game equips one: a bot's that went down beside a person, whose game goes on.
type CursorRespawnRequestPayload struct {
	Slot uint8 `toml:"slot"`
}

// CursorMoveRequestPayload asks for an absolute placement of an explicitly named cursor;
// the producer has already validated the destination. Pointer marks a cell the mouse
// named, which APM admits at a lower rate.
type CursorMoveRequestPayload struct {
	Entity  core.Entity `toml:"entity"`
	X       int         `toml:"x"`
	Y       int         `toml:"y"`
	Pointer bool        `toml:"pointer,omitempty"`
}

// CursorMovedPayload announces the position CursorSystem applied
type CursorMovedPayload struct {
	Entity core.Entity `toml:"entity"`
	X      int         `toml:"x"`
	Y      int         `toml:"y"`
}

// CursorSetLocalPayload names the roster slot input and the camera follow
type CursorSetLocalPayload struct {
	Slot uint8 `toml:"slot"`
}

// --- Fuse ---

// FuseEffect is what plays a fusion and carries its spawn: the spirits its sources
// fly in, or a materialize over the footprint
type FuseEffect int

const (
	FuseEffectNone        FuseEffect = iota // As FuseEffectSpirit
	FuseEffectSpirit                        // Spirits fly the sources in, and the species lands as they arrive
	FuseEffectMaterialize                   // A materialize over the footprint, and the species lands as it ends
)

var fuseEffectNames = [...]string{FuseEffectNone: "none", FuseEffectSpirit: "spirit", FuseEffectMaterialize: "materialize"}

// FuseRequestPayload asks for one fusion into Target, played by Effect, from Entities
// when it names any (failing when one no longer stands), else from what each Sources
// row sweeps. A participant's takes its drains; a Shared one takes unit composites, by
// entity or row, on every instance, and drains by row on the one simulating Cursor
// (the first participant's when 0), which also plays the effect that lands Target.
type FuseRequestPayload struct {
	Sources  []FuseSource          `toml:"sources"`
	Entities []core.Entity         `toml:"entities"`
	Cursor   core.Entity           `toml:"cursor"`
	Target   component.SpeciesType `toml:"target"`
	Effect   FuseEffect            `toml:"effect"`
}

// FuseSource is a sweep's Count sources of one species, every one when Count is 0
type FuseSource struct {
	Species component.SpeciesType `toml:"species"`
	Count   int                   `toml:"count"`
}

// --- Quasar ---

// QuasarSpawnRequestPayload contains coordinates for creation
type QuasarSpawnRequestPayload struct {
	X int `toml:"x"`
	Y int `toml:"y"`
}

// --- Swarm ---

// SwarmSpawnRequestPayload contains coordinates for creation, the target group the
// swarm homes on, the cursors' at zero, and the gateway that sent it, if any
type SwarmSpawnRequestPayload struct {
	X             int         `toml:"x"`
	Y             int         `toml:"y"`
	TargetGroupID uint8       `toml:"target_group_id"`
	Gateway       core.Entity `toml:"gateway"`
}

// KrakenSpawnRequestPayload defaults (0, 0) to the map center, and hit points of 0
// or fewer to parameter.KrakenInitialHP.
type KrakenSpawnRequestPayload struct {
	X  int `toml:"x"`
	Y  int `toml:"y"`
	HP int `toml:"hp"`
}

// DevourerSpawnRequestPayload defaults hit points of 0 or fewer to
// parameter.DevourerInitialHP
type DevourerSpawnRequestPayload struct {
	HP int `toml:"hp"`
}

// --- Behavior ---

// BehaviorSpawnRequestPayload names the program whose species spawns at the cell,
// or, with an edge, on that edge of the map (Cell)
type BehaviorSpawnRequestPayload struct {
	Program string  `toml:"program"`
	X       int     `toml:"x"`
	Y       int     `toml:"y"`
	Edge    MapEdge `toml:"edge"`
	Inset   int     `toml:"inset"`
}

func (p *BehaviorSpawnRequestPayload) NamedProgram() (string, bool) { return p.Program, true }

// Cell is the cell the request names on a width by height map. An edge holds it on
// that edge's line; along the edge it counts from the inset, wrapping over the cells
// the insets at both ends leave, so a draw over any range lands on one of them.
func (p *BehaviorSpawnRequestPayload) Cell(width, height int) (int, int) {
	if p.Edge == MapEdgeNone || int(p.Edge) >= len(mapEdgeSpecs) {
		return p.X, p.Y
	}
	e := mapEdgeSpecs[p.Edge]
	if e.vertical {
		return edgeLine(e.far, width), alongEdge(p.Y, p.Inset, height)
	}
	return alongEdge(p.X, p.Inset, width), edgeLine(e.far, height)
}

// MapAnchor is the point of the map a cell counts from: a corner, the middle of an
// edge or the center, the top left where none is named. Its values are a 3x3 grid in
// reading order, which Cell reads an axis at a time.
type MapAnchor uint8

const (
	MapAnchorTopLeft MapAnchor = iota
	MapAnchorTop
	MapAnchorTopRight
	MapAnchorLeft
	MapAnchorCenter
	MapAnchorRight
	MapAnchorBottomLeft
	MapAnchorBottom
	MapAnchorBottomRight
	mapAnchorCount
)

var mapAnchorNames = [mapAnchorCount]string{
	"top_left", "top", "top_right", "left", "center", "right", "bottom_left", "bottom", "bottom_right",
}

// Cell is the cell (x, y) counted from a on a width by height map
func (a MapAnchor) Cell(x, y, width, height int) (int, int) {
	if a >= mapAnchorCount {
		return x, y
	}
	return x + anchorLine(a%3, width), y + anchorLine(a/3, height)
}

// anchorLine is the first, the middle or the last of n lines
func anchorLine(place MapAnchor, n int) int {
	switch place {
	case 1:
		return n / 2
	case 2:
		return n - 1
	}
	return 0
}

// Anchored is a payload that keeps the anchor its cell counts from and resolves it
// as it applies, where what it places is placed again after the request
type Anchored interface {
	SetOrigin(MapAnchor)
}

// MapEdge anchors a cell to an edge of the map; MapEdgeNone names the cell as given
type MapEdge uint8

const (
	MapEdgeNone MapEdge = iota
	MapEdgeLeft
	MapEdgeRight
	MapEdgeTop
	MapEdgeBottom
)

// mapEdgeSpec is what an edge fixes: the column (vertical) or the row, and the last
// one (far) or the first
type mapEdgeSpec struct {
	name     string
	vertical bool
	far      bool
}

var mapEdgeSpecs = [...]mapEdgeSpec{
	MapEdgeNone:   {name: "none"},
	MapEdgeLeft:   {name: "left", vertical: true},
	MapEdgeRight:  {name: "right", vertical: true, far: true},
	MapEdgeTop:    {name: "top"},
	MapEdgeBottom: {name: "bottom", far: true},
}

// edgeLine is the first or the last of n lines
func edgeLine(far bool, n int) int {
	if far {
		return n - 1
	}
	return 0
}

// alongEdge is v counted from the inset and wrapped over the n cells less the inset
// at both ends; an inset past the middle keeps the middle cell or two
func alongEdge(v, inset, n int) int {
	lo := max(0, min(inset, (n-1)/2))
	span := max(1, n-2*lo)
	return lo + (v%span+span)%span
}

// BehaviorCancelRequestPayload names the program canceled; empty names every program
type BehaviorCancelRequestPayload struct {
	Program string `toml:"program"`
}

func (p *BehaviorCancelRequestPayload) NamedProgram() (string, bool) {
	return p.Program, p.Program != ""
}

// BehaviorSignalRequestPayload raises Signal, one its program declares, on Count of
// the program's instances that an edge out of their state takes it on and that do not
// hold it yet, every one of them for a Count of 0
type BehaviorSignalRequestPayload struct {
	Program component.SpeciesType    `toml:"program"`
	Signal  component.BehaviorSignal `toml:"signal"`
	Count   int                      `toml:"count"`
}

// MapLayRequestPayload lays one of the scenario's maps, its top left at the cell:
// what its legend names stands there as its own request would stand it
type MapLayRequestPayload struct {
	Map component.MapID `toml:"map"`
	X   int             `toml:"x"`
	Y   int             `toml:"y"`
}

// --- Environment ---

// WindStartPayload starts one field of the gameplay wind, in place of the field of
// its form and beside every other: the uniform one, which blows along Direction, in
// radians on the map, zero right and pi/2 down, or the radial one about X, Y turned
// by Direction. Force is in relative-mass cells/second squared; each affected
// species receives acceleration Force / its profile mass.
type WindStartPayload struct {
	Force     float64       `toml:"force"`
	Direction float64       `toml:"direction"`
	Duration  time.Duration `toml:"duration"`
	Radial    bool          `toml:"radial"` // blows about X, Y, round on screen: Direction 0 straight out, pi/2 round it clockwise
	X         int           `toml:"x"`
	Y         int           `toml:"y"`
	Reach     float64       `toml:"reach"` // columns over which a radial wind fades to nothing; 0 blows alike everywhere
}

// DriftStartPayload sets loose glyphs drifting along Direction (radians, as for
// wind) at Speed cells/second, each level at its own parallax fraction and rows
// scaled for the cell aspect. DurationMs 0 drifts until canceled. Scenery makes
// the text placed while it drifts scenery (ProtectScenery) for life. EaseMs eases
// each layer from how it drifts now, at rest when no drift runs, at once when 0.
type DriftStartPayload struct {
	Direction  float64 `toml:"direction"`
	Speed      float64 `toml:"speed"`
	DurationMs int64   `toml:"duration_ms"`
	EaseMs     int64   `toml:"ease_ms"`
	Scenery    bool    `toml:"scenery"`
}

// DriftCancelPayload ends the drift at once, or eases it to a rest over EaseMs and
// then ends it
type DriftCancelPayload struct {
	EaseMs int64 `toml:"ease_ms"`
}

// --- Post-Process ---

// StrobeRequestPayload scopes a flash to one owned cursor, or all local cursors
// when zero, with its color and duration.
type StrobeRequestPayload struct {
	Color      color.RGB   `toml:"color"`
	Intensity  float64     `toml:"intensity"`   // Base intensity 0.0-1.0
	DurationMs int64       `toml:"duration_ms"` // 0 = default value from parameters
	Cursor     core.Entity `toml:"cursor"`      // 0 = session-wide
}

// --- Spirit ---

// SpiritSpawnRequestPayload contains parameters to spawn a spirit entity
type SpiritSpawnRequestPayload struct {
	// Starting position (grid coordinates)
	StartX int `toml:"start_x"`
	StartY int `toml:"start_y"`
	// Target convergence position (grid coordinates)
	TargetX   int                   `toml:"target_x"`
	TargetY   int                   `toml:"target_y"`
	Char      rune                  `toml:"char"`
	BaseColor component.SpiritColor `toml:"base_color"`
	// Species is the species the spirit's arrival lands, its header on LandX, LandY,
	// so a drain pair's swarm rides its spirit; SpeciesNone lands nothing
	Species component.SpeciesType `toml:"species"`
	LandX   int                   `toml:"land_x"`
	LandY   int                   `toml:"land_y"`
}

// --- Lightning ---

// LightningSpawnRequestPayload contains parameters to spawn a lightning entity
type LightningSpawnRequestPayload struct {
	Owner        core.Entity                  `toml:"owner"`
	OriginX      int                          `toml:"origin_x"`
	OriginY      int                          `toml:"origin_y"`
	TargetX      int                          `toml:"target_x"`
	TargetY      int                          `toml:"target_y"`
	OriginEntity core.Entity                  `toml:"origin_entity"` // 0 = use OriginX/Y as static
	TargetEntity core.Entity                  `toml:"target_entity"` // 0 = use TargetX/Y as static
	PathSeed     uint64                       // 0 = system generates
	Duration     time.Duration                `toml:"duration"`
	ColorType    component.LightningColorType `toml:"color_type"`
	Tracked      bool                         `toml:"tracked"` // If true, entity persists and target can be updated
}

// LightningUpdateRequestPayload retargets a tracked bolt
type LightningUpdateRequestPayload struct {
	Owner        core.Entity `toml:"owner"`
	TargetX      int         `toml:"target_x"`
	TargetY      int         `toml:"target_y"`
	TargetEntity core.Entity `toml:"target_entity"` // 0 = TargetX/Y as static
}

// LightningDespawnRequestPayload specifies lightning removal criteria
type LightningDespawnRequestPayload struct {
	Owner        core.Entity `toml:"owner"`         // Required
	TargetEntity core.Entity `toml:"target_entity"` // 0 = removes all from owner
}

// --- Combat ---

// CrossingID gives derived outcomes a stable seed across receiver timing: producer
// identity and wire sequence. Zero means no originating crossing.
type CrossingID struct {
	CrossingSource uint32 `toml:"crossing_source"`
	CrossingSeq    uint64 `toml:"crossing_seq"`
}

// StampCrossing is written once, by the producer, before the frame is encoded.
func (c *CrossingID) StampCrossing(source uint32, seq uint64) {
	c.CrossingSource, c.CrossingSeq = source, seq
}

// Seed is this artifact's own random source, salted so one artifact's several
// draws do not repeat. False for an event that never crossed: every instance
// produces those at the same tick in the same order, so the stream is the right
// source there.
func (c CrossingID) Seed(salt uint64) (uint64, bool) {
	if c.CrossingSeq == 0 {
		return 0, false
	}
	return vmath.MixChain(uint64(c.CrossingSource), c.CrossingSeq, salt), true
}

// CombatAttackDirectRequestPayload contains direct attack information.
// HasOrigin/HasVelocity carry the emitter's geometry explicitly, so a player-domain
// emitter (orb, tracer, bullet) describes itself without naming its entity.
type CombatAttackDirectRequestPayload struct {
	CrossingID
	OwnerEntity    core.Entity                `toml:"owner_entity"`
	OriginEntity   core.Entity                `toml:"origin_entity"`
	TargetEntity   core.Entity                `toml:"target_entity"`
	HitEntity      core.Entity                `toml:"hit_entity"`
	OriginVelX     float64                    `toml:"origin_vel_x"`
	OriginVelY     float64                    `toml:"origin_vel_y"`
	OriginX        int                        `toml:"origin_x"`
	OriginY        int                        `toml:"origin_y"`
	AttackType     component.CombatAttackType `toml:"attack_type"`
	HasOrigin      bool                       `toml:"has_origin"`
	HasVelocity    bool                       `toml:"has_velocity"`
	ChainDepth     uint8                      `toml:"chain_depth"`
	RootAttackType component.CombatAttackType `toml:"root_attack_type"` // Chains share their originating weapon's immunity.
	Scale          uint8                      `toml:"scale"`            // Damage multiplier, which a chain keeps; zero is one
}

// IsDerived reports a chain follow-up, which the receiver produces from the root
// hit the wire carried; sending both would apply the chain twice (D-5).
func (p *CombatAttackDirectRequestPayload) IsDerived() bool { return p.ChainDepth > 0 }

// CombatAttackAreaRequestPayload contains area attack information.
// An empty HitEntities is the implicit single-hit form: the hit set is exactly
// {TargetEntity}. Single-cell targets use it to emit no per-event slice.
type CombatAttackAreaRequestPayload struct {
	CrossingID
	HitEntities  []core.Entity              `toml:"hit_entities"`
	AttackType   component.CombatAttackType `toml:"attack_type"`
	OwnerEntity  core.Entity                `toml:"owner_entity"`
	OriginEntity core.Entity                `toml:"origin_entity"`
	TargetEntity core.Entity                `toml:"target_entity"`
	// HasOrigin marks origin position for knockback direction (e.g., explosion center)
	// Without it OriginEntity position is used
	HasOrigin      bool                       `toml:"has_origin"`
	OriginX        int                        `toml:"origin_x"`
	OriginY        int                        `toml:"origin_y"`
	ChainDepth     uint8                      `toml:"chain_depth"`
	RootAttackType component.CombatAttackType `toml:"root_attack_type"`
	Scale          uint8                      `toml:"scale"`             // Damage multiplier; zero is one
	Charged        bool                       `toml:"charged,omitempty"` // The weapon was at its cap; the profile's Charged chain fires
}

// CombatHealRequestPayload adds uncapped hit points to a live target.
type CombatHealRequestPayload struct {
	TargetEntity core.Entity `toml:"target_entity"`
	Amount       int         `toml:"amount"`
}

// SpeciesKilledPayload carries species identity, death position, and player credit.
// KillerEntity is the cursor that dealt the fatal damage, or zero for lifecycle
// deaths and attacks not owned by a cursor.
type SpeciesKilledPayload struct {
	Entity       core.Entity           `toml:"entity"`
	KillerEntity core.Entity           `toml:"killer_entity"`
	X            int                   `toml:"x"` // -1 when no death position is available
	Y            int                   `toml:"y"` // -1 when no death position is available
	Species      component.SpeciesType `toml:"species"`
	SubType      component.SubType     `toml:"sub_type"`
}

// SpeciesCreatedPayload announces one fully initialized species instance.
// Genes and EvalID are populated only for GA-managed instances.
type SpeciesCreatedPayload struct {
	Entity      core.Entity           `toml:"entity"`
	Species     component.SpeciesType `toml:"species"`
	SubType     component.SubType     `toml:"sub_type"`
	X           int                   `toml:"x"`            // -1 when the species has no single position
	Y           int                   `toml:"y"`            // -1 when the species has no single position
	MemberCount int                   `toml:"member_count"` // Composite members; zero for non-composites
	Genes       []float64             `toml:"genes"`
	EvalID      uint64                `toml:"eval_id"`
}

// SpeciesLandRequestPayload is the species a carrier held, landing with its header
// on X, Y, the nearest place its footprint fits when that cell does not, and with
// HP hit points where its spawn takes them, 0 its default; a gateway's names it and
// whether it is one of its wave, which a data species keeps. Cursor is the one whose
// drains fused into it, which alone crosses; a Shared landing names none
type SpeciesLandRequestPayload struct {
	Species component.SpeciesType `toml:"species"`
	X       int                   `toml:"x"`
	Y       int                   `toml:"y"`
	HP      int                   `toml:"hp"`
	Gateway core.Entity           `toml:"gateway"`
	Wave    bool                  `toml:"wave"`
	Cursor  core.Entity           `toml:"cursor"`
}

// --- Loot ---

// LootSpawnRequestPayload names an event drop's kind and cell; no drop table is
// rolled. A still drop stays at its cell, and ReturnMs above 0 brings one collected
// back there that long after, no life running out on it.
type LootSpawnRequestPayload struct {
	Type     component.LootType `toml:"type"`
	X        int                `toml:"x"`
	Y        int                `toml:"y"`
	Still    bool               `toml:"still"`
	ReturnMs int64              `toml:"return_ms"`
}

// --- Missile ---

// MissileSpawnRequestPayload contains missile spawn parameters
type MissileSpawnRequestPayload struct {
	Targets     []core.Entity          `toml:"targets"`      // Prioritized target entities
	HitEntities []core.Entity          `toml:"hit_entities"` // Corresponding hit points (member or same as target)
	OwnerEntity core.Entity            `toml:"owner_entity"` // Cursor, or a mount's Shared host
	OriginX     int                    `toml:"origin_x"`
	OriginY     int                    `toml:"origin_y"`
	Count       int                    `toml:"count"`
	Hostile     bool                   `toml:"hostile"` // A mount's: targets cursors
	Damage      component.CursorDamage `toml:"damage"`  // A hostile blast's cost to each cursor in it
}

// Fault holds each missile sent at a target to a hit entity, and a volley to the missiles
// its stagger, which slows each behind the last, leaves flying.
func (p *MissileSpawnRequestPayload) Fault() string {
	const most = int(1 / parameter.MissileStaggerFactor)
	switch {
	case len(p.Targets) > 0 && len(p.HitEntities) == 0:
		return "targets are named with no hit_entities"
	case p.Count > most:
		return fmt.Sprintf("count %d is over the %d a volley holds", p.Count, most)
	}
	return ""
}

// --- Bullet ---

// BulletSpawnRequestPayload requests creation of a linear projectile
type BulletSpawnRequestPayload struct {
	OriginX     float64                    `toml:"origin_x"`
	OriginY     float64                    `toml:"origin_y"`
	VelX        float64                    `toml:"vel_x"`
	VelY        float64                    `toml:"vel_y"`
	Owner       core.Entity                `toml:"owner"`
	MaxLifetime time.Duration              `toml:"max_lifetime"`
	Hostile     bool                       `toml:"hostile"` // A mount's: strikes cursors for Damage
	Damage      component.CursorDamage     `toml:"damage"`
	Attack      component.CombatAttackType `toml:"attack"` // A cursor's: resolves against species
}

// --- Marker ---

// MarkerSpawnRequestPayload for marker creation
type MarkerSpawnRequestPayload struct {
	X         int                   `toml:"x"`
	Y         int                   `toml:"y"`
	Width     int                   `toml:"width"`
	Height    int                   `toml:"height"`
	Intensity float64               `toml:"intensity"` // 0.0-1.0
	Duration  time.Duration         `toml:"duration"`
	PulseRate float64               `toml:"pulse_rate"` // Hz, 0 = none
	Color     color.RGB             `toml:"color"`
	Shape     component.MarkerShape `toml:"shape"`
	FadeMode  component.MarkerFade  `toml:"fade_mode"`
}

// --- Button ---

// ButtonSpawnRequestPayload names a button's key, one printable character, its color
// and the sound bank name it plays
type ButtonSpawnRequestPayload struct {
	Key   string    `toml:"key"`
	Color color.RGB `toml:"color"`
	Sound string    `toml:"sound"`
}

// ButtonLightRequestPayload names a button by its 1-based place in the row
type ButtonLightRequestPayload struct {
	Button     int   `toml:"button"`
	DurationMs int64 `toml:"duration_ms"`
}

// --- Motion Marker ---

// MotionMarkerShowPayload contains direction for colored marker display
type MotionMarkerShowPayload struct {
	DirectionX int `toml:"direction_x"` // -1, 0, 1
	DirectionY int `toml:"direction_y"` // -1, 0, 1
}

// --- Mode ---

// ModeChangedPayload contains the new mode
type ModeChangedPayload struct {
	Mode core.GameMode `toml:"mode"`
}

// --- Wall ---

// WallSpawnRequestPayload contains parameters for single wall cell creation
type WallSpawnRequestPayload struct {
	X             int                     `toml:"x"`
	Y             int                     `toml:"y"`
	Char          rune                    `toml:"char"`
	FgColor       color.RGB               `toml:"fg_color"`
	BgColor       color.RGB               `toml:"bg_color"`
	CollisionMode WallBatchCollisionMode  `toml:"collision_mode"`
	BoxStyle      component.BoxDrawStyle  `toml:"box_style"` // Box-drawing style (0=none, 1=single, 2=double)
	RenderFg      bool                    `toml:"render_fg"`
	RenderBg      bool                    `toml:"render_bg"`
	BlockMask     component.WallBlockMask `toml:"block_mask"`
}

// WallBatchCollisionMode defines behavior when batch spawn encounters existing walls
type WallBatchCollisionMode uint8

const (
	// WallBatchSkipBlocked skips positions occupied by existing walls
	WallBatchSkipBlocked WallBatchCollisionMode = iota
	// WallBatchOverwrite destroys existing walls and spawns new ones at their positions
	WallBatchOverwrite
	// WallBatchFailIfBlocked aborts entire batch if any target position has a wall
	WallBatchFailIfBlocked
)

var collisionModeNames = [...]string{
	WallBatchSkipBlocked:   "skip_blocked",
	WallBatchOverwrite:     "overwrite",
	WallBatchFailIfBlocked: "fail_if_blocked",
}

// WallBatchSpawnRequestPayload contains parameters for bulk wall creation
// Cells use offset coordinates relative to anchor (X, Y)
// BoxStyle at payload level applies to all cells (per-cell BoxStyle in WallCellDef ignored)
type WallBatchSpawnRequestPayload struct {
	Cells         []component.WallCellDef `toml:"cells"`
	X             int                     `toml:"x"`          // Anchor position
	Y             int                     `toml:"y"`          // Anchor position
	BlockMask     component.WallBlockMask `toml:"block_mask"` // Applied to all cells
	BoxStyle      component.BoxDrawStyle  `toml:"box_style"`  // Applied to all cells
	CollisionMode WallBatchCollisionMode  `toml:"collision_mode"`
	Composite     bool                    `toml:"composite"` // If true, create header/member structure
}

// WallCompositeSpawnRequestPayload contains parameters for multi-cell wall structure
type WallCompositeSpawnRequestPayload struct {
	Cells         []component.WallCellDef `toml:"cells"`
	X             int                     `toml:"x"` // Anchor position
	Y             int                     `toml:"y"`
	BlockMask     component.WallBlockMask `toml:"block_mask"` // Applied to all cells
	CollisionMode WallBatchCollisionMode  `toml:"collision_mode"`
	BoxStyle      component.BoxDrawStyle  `toml:"box_style"` // Applied to all cells
}

// WallPatternSpawnRequestPayload contains parameters for pattern-based wall creation
type WallPatternSpawnRequestPayload struct {
	Path          string                  `toml:"path"`       // Name below a config root's image/
	X             int                     `toml:"x"`          // Anchor X position
	Y             int                     `toml:"y"`          // Anchor Y position
	BlockMask     component.WallBlockMask `toml:"block_mask"` // Applied to all cells
	CollisionMode WallBatchCollisionMode  `toml:"collision_mode"`
}

// WallDespawnRequestPayload contains parameters for wall removal
type WallDespawnRequestPayload struct {
	X      int  `toml:"x"`
	Y      int  `toml:"y"`
	Width  int  `toml:"width"`  // 0 = single cell
	Height int  `toml:"height"` // 0 = single cell
	All    bool `toml:"all"`    // True = clear all walls
}

// WallMaskChangeRequestPayload modifies blocking behavior of existing walls
type WallMaskChangeRequestPayload struct {
	X         int                     `toml:"x"`
	Y         int                     `toml:"y"`
	Width     int                     `toml:"width"`
	Height    int                     `toml:"height"`
	BlockMask component.WallBlockMask `toml:"block_mask"`
}

// WallSpawnedPayload notifies of wall creation completion
type WallSpawnedPayload struct {
	X            int         `toml:"x"`
	Y            int         `toml:"y"`
	Width        int         `toml:"width"`
	Height       int         `toml:"height"`
	Count        int         `toml:"count"`
	HeaderEntity core.Entity `toml:"header_entity"` // 0 for single walls
}

// WallDespawnedPayload notifies of wall destruction
type WallDespawnedPayload struct {
	X      int `toml:"x"`
	Y      int `toml:"y"`
	Width  int `toml:"width"`
	Height int `toml:"height"`
	Count  int `toml:"count"`
}

// MazeRoomSpec defines an explicit room in maze
type MazeRoomSpec struct {
	CenterX int `toml:"center_x"` // 0 = random placement
	CenterY int `toml:"center_y"` // 0 = random placement
	Width   int `toml:"width"`    // 0 = use default
	Height  int `toml:"height"`   // 0 = use default
}

// MazeSpawnRequestPayload configures maze generation
type MazeSpawnRequestPayload struct {
	// Reference types (GC scan boundary)
	Rooms []MazeRoomSpec `toml:"rooms"`

	// 8-byte scalars
	CellWidth         int                     `toml:"cell_width"`
	CellHeight        int                     `toml:"cell_height"`
	RoomCount         int                     `toml:"room_count"`
	DefaultRoomWidth  int                     `toml:"default_room_width"`
	DefaultRoomHeight int                     `toml:"default_room_height"`
	Braiding          float64                 `toml:"braiding"`
	FadeInMs          int64                   `toml:"fade_in_ms"` // 0 draws the walls whole at once
	BlockMask         component.WallBlockMask `toml:"block_mask"`

	// Mixed/smaller structs and scalars
	Visual        component.WallVisualConfig `toml:"visual"`
	CollisionMode WallBatchCollisionMode     `toml:"collision_mode"`
	Walled        bool                       `toml:"walled"` // keeps the outer wall, which is open otherwise
}

// RoomsOn is how many rooms its blocks leave space for on a map of a size, each three
// blocks across at the least and three from the next; a maze with no block has none
func (p *MazeSpawnRequestPayload) RoomsOn(width, height int) int {
	if p.CellWidth <= 0 || p.CellHeight <= 0 {
		return 0
	}
	return (width/p.CellWidth/6 + 1) * (height/p.CellHeight/6 + 1)
}

// Fault is FaultOn the largest map a run has
func (p *MazeSpawnRequestPayload) Fault() string {
	return p.FaultOn(parameter.MaxMapWidth, parameter.MaxMapHeight)
}

// FaultOn holds the middle of each room to a map of a size, and the rooms' own size and
// number, which a smaller map takes what it can of, to what the largest holds.
func (p *MazeSpawnRequestPayload) FaultOn(width, height int) string {
	if most := p.RoomsOn(parameter.MaxMapWidth, parameter.MaxMapHeight); most > 0 && p.RoomCount > most {
		return fmt.Sprintf("room_count %d is over the %d the largest map has room for", p.RoomCount, most)
	}
	for _, r := range append([]MazeRoomSpec{{Width: p.DefaultRoomWidth, Height: p.DefaultRoomHeight}}, p.Rooms...) {
		switch {
		case r.Width > parameter.MaxMapWidth || r.Height > parameter.MaxMapHeight:
			return fmt.Sprintf("a room %d by %d is larger than any map", r.Width, r.Height)
		case r.CenterX < 0 || r.CenterY < 0 || r.CenterX >= width || r.CenterY >= height:
			return fmt.Sprintf("a room's middle at %d, %d is off the map", r.CenterX, r.CenterY)
		}
	}
	return ""
}

// MazeSpawnedPayload is a maze as laid: its block, the cell in the middle of its
// first room, and the middle of an open block among the farthest from that room by
// the maze's own way, drawn at random, where a cursor that must cross it stands; -1
// for a cell the maze has none of
type MazeSpawnedPayload struct {
	CellWidth  int `toml:"cell_width"`
	CellHeight int `toml:"cell_height"`
	RoomX      int `toml:"room_x"`
	RoomY      int `toml:"room_y"`
	FarX       int `toml:"far_x"`
	FarY       int `toml:"far_y"`
}

// CaveStartPayload lays a cave across the map, its rock following cave.Config at the
// map's height, and scrolls it left at Speed columns a second, up to the soft cap. A
// mouth as wide as the map lays no rock in view, the cave entering past its right
// edge, and EventCaveEntered follows once the mouth and the ramp have scrolled past.
type CaveStartPayload struct {
	Seed       uint64                     `toml:"seed"`    // zero draws one
	Speed      float64                    `toml:"speed"`   // zero takes its default
	MinGap     int                        `toml:"min_gap"` // zero takes its default
	MaxGap     int                        `toml:"max_gap"` // zero takes its default
	MinWall    int                        `toml:"min_wall"`
	Wavelength int                        `toml:"wavelength"` // zero takes its default
	Swing      int                        `toml:"swing"`
	Detail     int                        `toml:"detail"`
	Ramp       int                        `toml:"ramp"`
	Octaves    int                        `toml:"octaves"`
	Reach      int                        `toml:"reach"` // zero caps no wall
	Mouth      int                        `toml:"mouth"`
	BlockMask  component.WallBlockMask    `toml:"block_mask"` // zero blocks everything
	Visual     component.WallVisualConfig `toml:"visual"`     // zero draws stone
	Art        string                     `toml:"art"`        // a stone art preset (pattern.ParseArtPreset), as EmitEvent's pick may name
}

// CaveStopPayload brings the cave's scroll to rest at once, or easing over EaseMs
type CaveStopPayload struct {
	EaseMs int64 `toml:"ease_ms"`
}

// CavePacePayload sets the running cave's scroll to Speed columns a second, above
// zero, easing from its pace over EaseMs or at once when 0; a halted cave resumes
type CavePacePayload struct {
	Speed  float64 `toml:"speed"`
	EaseMs int64   `toml:"ease_ms"`
}

// CaveOpenPayload widens the cave from the first column past the map's right edge,
// over Ramp columns (the cave's own ramp when 0), to Gap open rows centered (no rock at
// all when 0), and holds it open; EventCaveOpened follows once the opening fills the
// map. A cave opens once.
type CaveOpenPayload struct {
	Gap  int `toml:"gap"`
	Ramp int `toml:"ramp"`
}

// --- Pylon ---

// PylonSpawnRequestPayload contains parameters for pylon creation
type PylonSpawnRequestPayload struct {
	X       int  `toml:"x"`
	Y       int  `toml:"y"`
	RadiusX int  `toml:"radius_x"`
	RadiusY int  `toml:"radius_y"`
	MinHP   int  `toml:"min_hp"` // HP at edge, when == MaxHP all members uniform
	MaxHP   int  `toml:"max_hp"` // HP at center
	Inert   bool `toml:"inert"`  // nothing aims at it or hits it: a post, as a gateway's, not a target
}

// --- Snake ---

// SnakeSpawnRequestPayload contains coordinates for snake creation
type SnakeSpawnRequestPayload struct {
	X            int `toml:"x"`
	Y            int `toml:"y"`
	SegmentCount int `toml:"segment_count"` // Body segments to spawn (0 = default)
}

// --- Navigation ---

// TargetGroupUpdatePayload configures or updates a navigation target group
type TargetGroupUpdatePayload struct {
	GroupID uint8                `toml:"group_id"` // 0 = cursor (rarely set manually), 1+ = custom
	Type    component.TargetType `toml:"type"`
	Entity  core.Entity          `toml:"entity"` // For TargetEntity type
	PosX    int                  `toml:"pos_x"`  // For TargetPosition type
	PosY    int                  `toml:"pos_y"`  // For TargetPosition type
}

// TargetGroupRemovePayload removes a target group
type TargetGroupRemovePayload struct {
	GroupID uint8 `toml:"group_id"`
}

// RouteGraphRequestPayload requests route graph computation for a gateway-target pair,
// for the body the routes are for, the eye's when the footprint is zero
type RouteGraphRequestPayload struct {
	SourceX       int             `toml:"source_x"` // Gateway spawn position
	SourceY       int             `toml:"source_y"`
	RouteGraphID  uint32          `toml:"route_graph_id"` // Opaque ID, typically uint32(gatewayEntity); valid only while route-graph anchors are shared, the domain tag sits above bit 32
	TargetGroupID uint8           `toml:"target_group_id"`
	Footprint     vmath.Footprint `toml:"footprint"`
}

// SteeredBody reports whether a footprint is one a body steers by: its header on it, and
// no larger than the largest a data species may declare
func SteeredBody(f vmath.Footprint) bool {
	return f.Valid() && f.Width <= parameter.BehaviorFootprintMax && f.Height <= parameter.BehaviorFootprintMax
}

// Fault holds the footprint, where one is named, to a body that steers
func (p *RouteGraphRequestPayload) Fault() string {
	if f := p.Footprint; f != (vmath.Footprint{}) && !SteeredBody(f) {
		return fmt.Sprintf("a footprint %d by %d with its header at %d, %d is no body's, %d cells each way at most",
			f.Width, f.Height, f.HeaderX, f.HeaderY, parameter.BehaviorFootprintMax)
	}
	return ""
}

// RouteGraphComputedPayload signals route graph computation completion
type RouteGraphComputedPayload struct {
	RouteCount   int    `toml:"route_count"`
	RouteGraphID uint32 `toml:"route_graph_id"`
}

// --- Eye ---

// EyeSpawnRequestPayload contains eye spawn parameters
type EyeSpawnRequestPayload struct {
	Genes  []float64 `toml:"genes"`
	EvalID uint64    `toml:"eval_id"`

	X             int               `toml:"x"`
	Y             int               `toml:"y"`
	RouteID       int               `toml:"route_id"`       // -1 = shared flow field
	RouteGraphID  uint32            `toml:"route_graph_id"` // 0 = no route graph
	Type          component.EyeType `toml:"type"`
	TargetGroupID uint8             `toml:"target_group_id"`
}

// --- Tower ---

// TowerSpawnRequestPayload contains parameters for tower creation
type TowerSpawnRequestPayload struct {
	X             int                 `toml:"x"`
	Y             int                 `toml:"y"`
	RadiusX       int                 `toml:"radius_x"`
	RadiusY       int                 `toml:"radius_y"`
	MinHP         int                 `toml:"min_hp"`
	MaxHP         int                 `toml:"max_hp"`
	Type          component.TowerType `toml:"type"`
	TargetGroupID uint8               `toml:"target_group_id"` // Navigation target group
}

// --- Gateway ---

// GatewaySpawnRequestPayload stands a gateway on AnchorEntity, or re-arms the one it
// carries with this species and pace
type GatewaySpawnRequestPayload struct {
	AnchorEntity        core.Entity           `toml:"anchor_entity"`          // Parent entity (pylon header)
	BaseIntervalMs      int                   `toml:"base_interval_ms"`       // Spawn interval in milliseconds
	RateMultiplier      float64               `toml:"rate_multiplier"`        // <1.0 = accelerating, 1.0 = constant
	RateAccelIntervalMs int                   `toml:"rate_accel_interval_ms"` // How often multiplier applied (ms), 0 = disabled
	MinIntervalMs       int                   `toml:"min_interval_ms"`        // Floor interval in milliseconds
	OffsetX             int                   `toml:"offset_x"`
	OffsetY             int                   `toml:"offset_y"`
	Species             component.SpeciesType `toml:"species"`
	SubType             component.SubType     `toml:"sub_type"`
	GroupID             uint8                 `toml:"group_id"`        // Target group for spawned entities
	UseRouteGraph       bool                  `toml:"use_route_graph"` // If true, request route graph computation for this gateway
	Wave                bool                  `toml:"wave"`            // Its data species are a wave, announced once armed otherwise and all dead
}

// GatewayWavePayload names the anchor of a gateway whose wave is defeated, and its cell
type GatewayWavePayload struct {
	AnchorEntity core.Entity `toml:"anchor_entity"`
	X            int         `toml:"x"`
	Y            int         `toml:"y"`
}

// GatewayHoldRequestPayload holds the spawns and the rate's acceleration of the
// gateway on AnchorEntity, every gateway's when it is 0, for DurationMs or for what
// is left of a longer hold
type GatewayHoldRequestPayload struct {
	DurationMs   int         `toml:"duration_ms"`
	AnchorEntity core.Entity `toml:"anchor_entity"`
}

// GatewaySendRequestPayload has the gateway on AnchorEntity send one of Species now,
// whatever it spawns at its own pace
type GatewaySendRequestPayload struct {
	AnchorEntity core.Entity           `toml:"anchor_entity"`
	Species      component.SpeciesType `toml:"species"`
	SubType      component.SubType     `toml:"sub_type"`
}

// GatewayDespawnRequestPayload requests removal of gateway anchored to entity
type GatewayDespawnRequestPayload struct {
	AnchorEntity core.Entity `toml:"anchor_entity"`
}

// GatewayDespawnedPayload emitted when a gateway is cleaned up
type GatewayDespawnedPayload struct {
	GatewayEntity core.Entity `toml:"gateway_entity"`
	AnchorEntity  core.Entity `toml:"anchor_entity"`
}

// --- Square ---

// SquareSpawnRequestPayload lays a magic square centered on a cell: Layout names the
// digit of each place row by row, Groups the digits of each kind in SquareKind
// order. A zero block size takes the default. ShieldStep is the energy a step of
// its cursor's shield's color spans, zero leaving that shield fighter's.
type SquareSpawnRequestPayload struct {
	X           int      `toml:"x"`
	Y           int      `toml:"y"`
	Layout      string   `toml:"layout"`
	Groups      []string `toml:"groups"`
	BlockWidth  int      `toml:"block_width"`
	BlockHeight int      `toml:"block_height"`
	ShieldStep  int64    `toml:"shield_step"`
}

// SquareSpellPayload names the kind whose blocks filled a lit spell's places
type SquareSpellPayload struct {
	Kind component.SquareKind `toml:"kind"`
}

// SquareAlignedPayload names the kind that fired and its line: the top row, the
// bottom row, the left column, the right, the middle row, the middle column
type SquareAlignedPayload struct {
	Kind component.SquareKind `toml:"kind"`
	Line int                  `toml:"line"`
}

// HeatEmberRequestPayload lights the ember of a cursor or puts it out, as a scenario
// that answers a heat burst its own way does
type HeatEmberRequestPayload struct {
	Entity core.Entity `toml:"entity"`
	Lit    bool        `toml:"lit"`
}

// BurstSpendRequestPayload names the cursor whose burst meter empties
type BurstSpendRequestPayload struct {
	Entity core.Entity `toml:"entity"`
}

// DeathWaveRequestPayload names the cursor a death wave runs out from; a zero field
// takes component.DeathWave's
type DeathWaveRequestPayload struct {
	Entity     core.Entity `toml:"entity"`
	Reach      float64     `toml:"reach"`       // columns from the cursor; 0 = the map's far corner
	DurationMs int64       `toml:"duration_ms"` // the run out to its reach
	Color      color.RGB   `toml:"color"`       // its band's; zero = its cursor's polarity's
}

// SquareHitPayload names a square's cursor: the one a touch on its blocks cost, or
// whose shield fell
type SquareHitPayload struct {
	Entity core.Entity `toml:"entity"`
}

// --- Genetic ---

// ParameterBoundDef defines TOML-parsable bounds
type ParameterBoundDef struct {
	Min float64 `toml:"min"`
	Max float64 `toml:"max"`
}

// GeneticRegisterSpeciesPayload dynamically configures a species for GA tracking
type GeneticRegisterSpeciesPayload struct {
	Bounds             []ParameterBoundDef   `toml:"bounds"`
	PerturbationStdDev float64               `toml:"perturbation_std_dev"`
	GeneCount          int                   `toml:"gene_count"`
	ProbeBins          int                   `toml:"probe_bins"` // scout stratification bins for gene[0] (0 = uniform)
	Species            component.SpeciesType `toml:"species"`
	IsComposite        bool                  `toml:"is_composite"`
}

// GeneticAbandonEvalPayload is the information of species type evaluation that should be abandoned
type GeneticAbandonEvalPayload struct {
	EvalID  uint64                `toml:"eval_id"`
	Species component.SpeciesType `toml:"species"`
}

// --- Debug ---

// DebugFlowGroupPayload selects a navigation target group for debug overlays
type DebugFlowGroupPayload struct {
	GroupID uint8 `toml:"group_id"`
}
