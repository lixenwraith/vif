// Package behavior compiles a scenario's behavior programs, each the states, edges
// and prototype of a species defined by files, into pkg/machine graphs over the
// verbs a host's Vocabulary names, beside the loot and maps its entry declares.
// Names resolve once, at load; a compiled program runs only the host's native code.
package behavior

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vmath"
)

// programDoc is one program as its file holds it: the fsm dialect's state keys
// with the machine's additions, and the species' prototype
type programDoc struct {
	Initial   string               `toml:"initial"`
	Signals   []string             `toml:"signals"`
	Suspend   *guardDoc            `toml:"suspend"`
	Prototype *prototypeDoc        `toml:"prototype"`
	States    map[string]*stateDoc `toml:"states"`
	Global    []globalDoc          `toml:"global"`
}

type guardDoc struct {
	Guard     string         `toml:"guard"`
	GuardArgs map[string]any `toml:"guard_args"`
}

type stateDoc struct {
	DurationMs  int             `toml:"duration_ms"`
	Flags       []string        `toml:"flags"`
	Probe       string          `toml:"probe"`
	ProbeArgs   map[string]any  `toml:"probe_args"`
	OnEnter     []actionDoc     `toml:"on_enter"`
	OnUpdate    []actionDoc     `toml:"on_update"`
	OnExit      []actionDoc     `toml:"on_exit"`
	Cues        []cueDoc        `toml:"cues"`
	Transitions []transitionDoc `toml:"transitions"`
}

type actionDoc struct {
	Action  string `toml:"action"`
	Event   string `toml:"event"`
	Payload any    `toml:"payload"`
	Origin  any    `toml:"origin"`
}

// cueDoc is an effect at At thousandths of the entry's duration
type cueDoc struct {
	At      uint16 `toml:"at"`
	Action  string `toml:"action"`
	Event   string `toml:"event"`
	Payload any    `toml:"payload"`
	Origin  any    `toml:"origin"`
}

// transitionDoc is a state's edge; target is a name or a list of candidates, and
// fallback "hold" or { retry_ms }
type transitionDoc struct {
	Trigger   string         `toml:"trigger"`
	Guard     string         `toml:"guard"`
	GuardArgs map[string]any `toml:"guard_args"`
	Target    any            `toml:"target"`
	Actions   []actionDoc    `toml:"actions"`
	Fallback  any            `toml:"fallback"`
}

// globalDoc is an edge tried first in every step of the states From names
type globalDoc struct {
	From      []string       `toml:"from"`
	Guard     string         `toml:"guard"`
	GuardArgs map[string]any `toml:"guard_args"`
	Target    any            `toml:"target"`
	Actions   []actionDoc    `toml:"actions"`
	Fallback  any            `toml:"fallback"`
}

type candidateDoc struct {
	State      string         `toml:"state"`
	Guard      string         `toml:"guard"`
	GuardArgs  map[string]any `toml:"guard_args"`
	DurationMs int            `toml:"duration_ms"`
}

type retryDoc struct {
	RetryMs int `toml:"retry_ms"`
}

type prototypeDoc struct {
	Width      int        `toml:"width"`
	Height     int        `toml:"height"`
	Header     cellDoc    `toml:"header"`
	HP         int        `toml:"hp"`
	Combat     string     `toml:"combat"`
	Mass       float64    `toml:"mass"`
	Drops      string     `toml:"drops"`
	Contact    contactDoc `toml:"contact"`
	Physics    physicsDoc `toml:"physics"`
	LifetimeMs int        `toml:"lifetime_ms"`
	PatternMs  int        `toml:"pattern_ms"`
	Entrance   string     `toml:"entrance"`
	EntranceMs int        `toml:"entrance_ms"`
	Death      string     `toml:"death"`

	// Its own rows: what an attack family does to it, keyed by family, and the
	// materialize style its entrance plays
	Attacks     map[string]attackDoc `toml:"attacks"`
	Materialize *styleDoc            `toml:"materialize"`

	// The look: frames, the palettes their cells index, the color of a glyph
	// without an entry, the console pair a 256-color host draws, and the body
	// truecolor renders in place of the frames
	Frames []visual.LookFrame `toml:"frames"`
	Body   string             `toml:"body"`
	Fg     []color.RGB        `toml:"fg"`
	Bg     []color.RGB        `toml:"bg"`
	Color  color.RGB          `toml:"color"`
	Fg256  *uint8             `toml:"fg256"`
	Bg256  *uint8             `toml:"bg256"`
	Glow   bool               `toml:"glow"`
	Bar    *bool              `toml:"bar"`
}

type cellDoc struct {
	X int `toml:"x"`
	Y int `toml:"y"`
}

// physicsDoc is how the species flies: each key replaces its value in
// profile.BehaviorHoming, or parameter.BehaviorRestitution, and one left out keeps it
type physicsDoc struct {
	Speed         *float64 `toml:"speed"`
	Accel         *float64 `toml:"accel"`
	Drag          *float64 `toml:"drag"`
	ArrivalRadius *float64 `toml:"arrival_radius"`
	ArrivalDrag   *float64 `toml:"arrival_drag"`
	DeadZone      *float64 `toml:"dead_zone"`
	Restitution   *float64 `toml:"restitution"`
}

// attackDoc is one attack family's profile against the species: each key replaces
// its combat row's, and one left out keeps it
type attackDoc struct {
	Damage    *int   `toml:"damage"`
	Status    *bool  `toml:"status"`
	Knockback *bool  `toml:"knockback"`
	Death     string `toml:"death"` // what a kill by this family leaves of the body, in place of the species' death
}

// styleDoc is the species' materialize style: each key replaces the swarm's
type styleDoc struct {
	Color    *color.RGB `toml:"color"`
	FillMs   *int       `toml:"fill_ms"`
	HoldMs   *int       `toml:"hold_ms"`
	RecedeMs *int       `toml:"recede_ms"`
}

// contactDoc is energy drained through a shield and heat a bare cursor loses
type contactDoc struct {
	Energy int `toml:"energy"`
	Heat   int `toml:"heat"`
}

// combatRows are the rows a data species may fight as: the unit composites, whose
// damage lands on the header its members belong to
var combatRows = []component.CombatEntityType{component.CombatEntitySwarm, component.CombatEntityQuasar}

// reservedNames share kills.* with the species counters
var reservedNames = []string{"total", "uncredited"}

// wellNamed holds a name to [a-z][a-z0-9_]* of at most BehaviorNameMax bytes
func wellNamed(name string) bool {
	ok := len(name) > 0 && len(name) <= parameter.BehaviorNameMax && name[0] >= 'a' && name[0] <= 'z'
	for i := 1; ok && i < len(name); i++ {
		c := name[i]
		ok = c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
	}
	return ok
}

// checkName holds a program name to what its status keys and kill counter need
func checkName(name string) error {
	switch {
	case !wellNamed(name):
		return fmt.Errorf("program name %.32q is not [a-z][a-z0-9_]* of at most %d bytes", name, parameter.BehaviorNameMax)
	case slices.Contains(component.SpeciesNames[:], name):
		return fmt.Errorf("program name %q is a code species", name)
	case slices.ContainsFunc(component.MaterializeStyles[:], func(s component.MaterializeStyle) bool { return s.Name == name }):
		return fmt.Errorf("program name %q is a materialize style", name)
	case slices.Contains(reservedNames, name):
		return fmt.Errorf("program name %q is reserved by the kill counters", name)
	}
	return nil
}

// prototype validates d and makes it the species' plain data, its drops naming one
// of loot's tables or a code species'
func (d *prototypeDoc) prototype(name string, species component.SpeciesType, loot *component.LootSet) (component.BehaviorPrototype, error) {
	p := component.BehaviorPrototype{
		Name: name, Species: species,
		Footprint: vmath.Footprint{Width: d.Width, Height: d.Height, HeaderX: d.Header.X, HeaderY: d.Header.Y},
		HitPoints: d.HP, Mass: d.Mass,
		Contact:          component.CursorDamage{EnergyDrain: d.Contact.Energy, HeatDelta: -d.Contact.Heat},
		Lifetime:         time.Duration(d.LifetimeMs) * time.Millisecond,
		Pattern:          time.Duration(d.PatternMs) * time.Millisecond,
		EntranceDuration: time.Duration(d.EntranceMs) * time.Millisecond,
		Glow:             d.Glow,
		Barless:          d.Bar != nil && !*d.Bar,
	}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	limit := parameter.BehaviorFootprintMax
	if d.Width < 1 || d.Width > limit || d.Height < 1 || d.Height > limit {
		fail("width and height %d×%d outside 1..%d", d.Width, d.Height, limit)
	} else {
		if !p.Footprint.Valid() {
			fail("header {%d, %d} outside the %d×%d footprint", d.Header.X, d.Header.Y, d.Width, d.Height)
		}
		art := visual.LookArt{Fg: d.Fg, Bg: d.Bg, Color: d.Color, Body: d.Body, Frames: d.Frames}
		if d.Fg256 != nil && d.Bg256 != nil {
			art.Fg256, art.Bg256, art.Console = *d.Fg256, *d.Bg256, true
		}
		var err error
		if p.Look, err = visual.CompileLook(d.Width, d.Height, art); err != nil {
			errs = append(errs, err)
		}
	}
	if (d.Fg256 == nil) != (d.Bg256 == nil) {
		fail("fg256 and bg256 come together, the pair a 256-color host draws")
	}
	if len(d.Frames) > 1 && d.PatternMs <= 0 {
		fail("pattern_ms %d: %d frames need a positive period", d.PatternMs, len(d.Frames))
	}
	if d.HP <= 0 {
		fail("hp %d is not positive", d.HP)
	}
	if d.Mass < 0 {
		fail("mass %v is negative", d.Mass)
	}
	if d.Contact.Energy < 0 || d.Contact.Heat < 0 {
		fail("contact energy and heat are what a touch costs, not negative")
	}
	if d.LifetimeMs < 0 {
		fail("lifetime_ms %d is negative", d.LifetimeMs)
	}
	if i := slices.Index(component.EntranceNames[:], d.Entrance); i >= 0 {
		p.Entrance = component.BehaviorEntrance(i)
	} else {
		fail("entrance %q is not one of %s", d.Entrance, strings.Join(component.EntranceNames[1:], ", "))
	}
	switch {
	case d.EntranceMs < 0:
		fail("entrance_ms %d is negative", d.EntranceMs)
	case d.EntranceMs > 0 && d.Entrance == "":
		fail("entrance_ms %d times no entrance: the species stands at once", d.EntranceMs)
	}
	// A kill leaves an effect of the body, which none of its cells is a particle of
	bodyEffects := component.DeathEffectNames[:component.DeathParticle]
	switch i := slices.Index(bodyEffects, d.Death); {
	case d.Death == "":
		p.Death = component.DeathScatter
	case i >= 0:
		p.Death = component.DeathEffect(i)
	default:
		fail("death %q is not one of %s", d.Death, strings.Join(bodyEffects, ", "))
	}

	if i := slices.IndexFunc(combatRows, func(r component.CombatEntityType) bool {
		return component.CombatEntityNames[r] == d.Combat
	}); i >= 0 {
		p.Combat = combatRows[i]
		for _, err := range d.attacks(&p) {
			fail("attacks: %w", err)
		}
	} else {
		names := make([]string, len(combatRows))
		for i, r := range combatRows {
			names[i] = component.CombatEntityNames[r]
		}
		fail("combat %q is not one of %s", d.Combat, strings.Join(names, ", "))
	}
	for _, err := range d.style(&p) {
		fail("materialize: %w", err)
	}
	p.Homing, p.Restitution = profile.BehaviorHoming, parameter.BehaviorRestitution
	for _, k := range []struct {
		key      string
		doc, set *float64
	}{
		{"speed", d.Physics.Speed, &p.Homing.BaseSpeed},
		{"accel", d.Physics.Accel, &p.Homing.HomingAccel},
		{"drag", d.Physics.Drag, &p.Homing.Drag},
		{"arrival_radius", d.Physics.ArrivalRadius, &p.Homing.ArrivalRadius},
		{"arrival_drag", d.Physics.ArrivalDrag, &p.Homing.ArrivalDragBoost},
		{"dead_zone", d.Physics.DeadZone, &p.Homing.DeadZone},
		{"restitution", d.Physics.Restitution, &p.Restitution},
	} {
		switch v := k.doc; {
		case v == nil:
		case math.IsNaN(*v) || math.IsInf(*v, 0):
			fail("physics: %s %v is not finite", k.key, *v)
		case *v < 0:
			fail("physics: %s %v is negative", k.key, *v)
		case *v > component.SpeedMax:
			fail("physics: %s %v is past %v", k.key, *v, float64(component.SpeedMax))
		default:
			*k.set = *v
		}
	}
	if p.Homing.HomingAccel == 0 {
		fail("physics: accel 0 never homes")
	}
	if p.Restitution > 1 {
		fail("physics: restitution %v keeps more speed than a bounce met", p.Restitution)
	}
	if p.Homing.ArrivalDragBoost > 0 && p.Homing.ArrivalRadius == 0 {
		fail("physics: arrival_drag %v ramps in over an arrival_radius, and that is 0", p.Homing.ArrivalDragBoost)
	}
	if d.Drops != "" {
		switch t, ok := profile.DropTableNamed(loot, d.Drops); {
		case !ok:
			fail("drops %q names no drop table", d.Drops)
		case len(t.Tiers) == 0:
			fail("drops %q: that table drops nothing", d.Drops)
		default:
			p.Drops = d.Drops
		}
	}

	if len(errs) > 0 {
		return component.BehaviorPrototype{}, errors.Join(errs...)
	}
	return p, nil
}

// attacks fills p's row from its combat row and its death, each family the
// prototype names taking the damage, effects and death it gives
func (d *prototypeDoc) attacks(p *component.BehaviorPrototype) (errs []error) {
	for atk := range component.CombatAttackTypeCount {
		p.Attacks[atk].Death = p.Death
		if base := profile.Defending(atk, p.Combat); base != nil {
			p.Attacks[atk].Damage, p.Attacks[atk].Effects = base.DamageValue, base.EffectMask
		}
	}
	row := component.CombatEntityNames[p.Combat]
	for _, family := range slices.Sorted(maps.Keys(d.Attacks)) {
		a := d.Attacks[family]
		atk := component.CombatAttackType(slices.Index(component.CombatAttackNames[:], family))
		base := profile.Defending(atk, p.Combat)
		switch {
		case atk < 0:
			errs = append(errs, fmt.Errorf("%q is not one of %s", family, strings.Join(component.CombatAttackNames[:], ", ")))
			continue
		case base == nil:
			errs = append(errs, fmt.Errorf("%s: the %s row takes no %s", family, row, family))
			continue
		case a.Damage != nil && *a.Damage < 0:
			errs = append(errs, fmt.Errorf("%s: damage %d is negative", family, *a.Damage))
		case a.Status != nil && *a.Status && base.EffectMask&component.CombatEffectStatus == 0:
			errs = append(errs, fmt.Errorf("%s: the %s row takes no status from it", family, row))
		case a.Knockback != nil && *a.Knockback && base.Collision == nil:
			errs = append(errs, fmt.Errorf("%s: the %s row takes no knockback from it", family, row))
		}
		own := &p.Attacks[atk]
		if a.Damage != nil {
			own.Damage = *a.Damage
		}
		if i := slices.Index(component.DeathEffectNames[:component.DeathParticle], a.Death); i >= 0 {
			own.Death = component.DeathEffect(i)
		} else if a.Death != "" {
			errs = append(errs, fmt.Errorf("%s: death %q is not one of %s", family, a.Death,
				strings.Join(component.DeathEffectNames[:component.DeathParticle], ", ")))
		}
		for _, k := range []struct {
			set *bool
			bit component.CombatEffectMask
		}{{a.Status, component.CombatEffectStatus}, {a.Knockback, component.CombatEffectKinetic}} {
			switch {
			case k.set == nil:
			case *k.set:
				own.Effects |= k.bit
			default:
				own.Effects &^= k.bit
			}
		}
	}
	return errs
}

// style makes p's materialize style the swarm's, named by the program, with the
// color and timings the prototype gives
func (d *prototypeDoc) style(p *component.BehaviorPrototype) (errs []error) {
	p.Materialize = component.MaterializeStyles[component.SpawnTypeSwarm]
	p.Materialize.Name, p.Materialize.Color = p.Name, visual.RgbMaterialize
	if d.Materialize == nil {
		return nil
	}
	if d.Materialize.Color != nil {
		p.Materialize.Color = *d.Materialize.Color
	}
	for _, k := range []struct {
		key string
		ms  *int
		set *time.Duration
	}{
		{"fill_ms", d.Materialize.FillMs, &p.Materialize.Fill},
		{"hold_ms", d.Materialize.HoldMs, &p.Materialize.Hold},
		{"recede_ms", d.Materialize.RecedeMs, &p.Materialize.Recede},
	} {
		switch {
		case k.ms == nil:
		case *k.ms < 0:
			errs = append(errs, fmt.Errorf("%s %d is negative", k.key, *k.ms))
		default:
			*k.set = time.Duration(*k.ms) * time.Millisecond
		}
	}
	if p.Materialize.Duration() <= 0 {
		errs = append(errs, errors.New("fill_ms, hold_ms and recede_ms play nothing"))
	}
	return errs
}
