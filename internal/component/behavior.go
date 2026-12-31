package component

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/pkg/machine"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// BehaviorState is a data species' place in its program's machine; a program's
// states take their values in sorted-name order
type BehaviorState uint8

// BehaviorSignal names a program's signal in a payload: 0 none, else its place in
// the program's signals from 1
type BehaviorSignal uint8

// BehaviorComponent is one data species instance: which program steps it and
// where it stands in it. Composite structure lives in HeaderComponent.
type BehaviorComponent struct {
	Program uint8 // index into Resources.Behaviors, the program's sorted-name order
	Machine machine.Instance[BehaviorState]

	PatternIndex   int           // glyph frame shown
	PatternElapsed time.Duration // time the frame has shown

	TargetX, TargetY int `in:"CellMin..CellMax"` // the cell StoreTarget kept, which a charge or teleport goes to
	PostX, PostY     int `in:"CellMin..CellMax"` // the cell its header spawned on, which `to = "post"` aims at

	Signals uint8 // the signals raised on it, a bit each in its program's order, until an edge takes one

	Gateway core.Entity // the gateway that sent it, 0 for none
	Wave    bool        // one of a wave that gateway sent, which it counts out

	Shielded     bool // Written from the machine's flags each step: damage and stun immunity
	TeleportLine bool // Written likewise: a teleport line runs from the header to the stored cell
	ChargeLine   bool // Written likewise: the charge line pulses toward the stored cell
	Landing      bool // Written likewise: a marker blinks where the body lands on the stored cell
}

// BehaviorPrototype is what a program declares about its species' body: plain data
// the behavior system, the renderers and the readers of the species tables take a
// data species' values from
type BehaviorPrototype struct {
	Name    string      // the program's name, which keys its status rows
	Species SpeciesType // SpeciesDataFirst plus the program's index
	Signals []string    // the signals it declares, signal n the bit n of an instance's

	Footprint vmath.Footprint // its body around the phantom head

	HitPoints        int
	Combat           CombatEntityType                 // the attack-matrix row its own starts from
	Attacks          [CombatAttackTypeCount]AttackRow // what each attack family does to it
	Homing           physics.HomingProfile            // what its homing steers by
	Restitution      float64                          // velocity it keeps on a wall or boundary bounce
	Mass             float64                          // in soft collision, knockback and wind; 0 takes no soft collision, flocking or wind
	Drops            string                           // the drop table its kills roll, by name; "" drops nothing
	Contact          CursorDamage                     // what touching it costs a cursor
	Lifetime         time.Duration                    // 0 = lives until killed or canceled
	Death            DeathEffect                      // what a kill leaves of its body
	Entrance         BehaviorEntrance                 // how it comes onto the map
	EntranceDuration time.Duration                    // how long the entrance plays, 0 = its materialize's own
	Materialize      MaterializeStyle                 // its own style, its entrance's, SpawnTypeDataFirst plus its index

	Look    Look          // its frames, cell by cell
	Pattern time.Duration // how long each frame shows
	Glow    bool          // its body is light of its own, which a dark sight leaves as drawn
	Barless bool          // no health bar stands by it
}

// AttackRow is what one attack family does to a data species: the damage its hit
// deals and the effects it leaves, its combat row's where the prototype names none
type AttackRow struct {
	Damage  int
	Effects CombatEffectMask
	Death   DeathEffect // what a kill by this family leaves of the body, the prototype's unless the row names one
}

// BehaviorEntrance is how a data species comes onto the map when it is asked for
type BehaviorEntrance uint8

const (
	EntranceNone        BehaviorEntrance = iota // it stands the tick it is asked for
	EntranceMaterialize                         // a materialize over its footprint, and it lands as that ends
)

// EntranceNames are a prototype's entrance keys, none naming EntranceNone
var EntranceNames = [...]string{EntranceNone: "", EntranceMaterialize: "materialize"}

// LookCell is one cell of a frame: its glyph and the one a console draws, none
// where 0, and its foreground and background palette entries, -1 for the look's
// color and for no background
type LookCell struct {
	Rune, Rune256 rune
	Fg, Bg        int8
	Attr          terminal.Attr
}

// Look is a composite's frames cell by cell, row-major, with the palettes they
// index, a data species' and an eye's alike. Where Console, a 256-color host draws
// every glyph in Fg256 and every background in Bg256.
type Look struct {
	Fg, Bg       []color.RGB
	Color        color.RGB // a glyph's without a foreground entry
	Fg256, Bg256 uint8
	Console      bool
	Body         uint8 // the row of visual.BodyLooks truecolor renders in place of the frames, 0 none
	Frames       [][]LookCell
}
