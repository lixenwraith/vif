package event

import (
	"fmt"
	"slices"
	"sync"

	"github.com/lixenwraith/audio/model"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/parameter"
)

// PayloadNames are the names a payload's enum fields take, each type's from its
// own table, and what a scenario declares: its behavior programs as species from
// SpeciesDataFirst and as materialize styles from SpawnTypeDataFirst, its loot
// kinds from LootCount, each in sorted-name order, its maps, and for a signal
// field the signals of the program named beside it.
func PayloadNames(d component.Declared) *dialect.Names {
	if len(d.Programs) == 0 && len(d.Loot) == 0 && len(d.Maps) == 0 {
		return codeNames()
	}
	names := codeNames().Clone()
	if len(d.Maps) > 0 {
		names.Enum[component.MapID](slices.Concat([]string{""}, slices.Sorted(slices.Values(d.Maps)))...)
	}
	if len(d.Programs) > 0 {
		programs := slices.Sorted(slices.Values(d.Programs))
		names.Enum[component.SpeciesType](slices.Concat(component.SpeciesNames[:], programs)...)
		names.Enum[component.SpawnType](slices.Concat(styleNames(), programs)...)
		for i, program := range programs {
			if signals := d.Signals[program]; len(signals) > 0 {
				species := component.SpeciesDataFirst + component.SpeciesType(i)
				names.Variant[component.BehaviorSignal](species, slices.Concat([]string{""}, signals)...)
			}
		}
	}
	if len(d.Loot) > 0 {
		names.Enum[component.LootType](slices.Concat(lootNames(), slices.Sorted(slices.Values(d.Loot)))...)
	}
	return names
}

// lootNames are the code's loot kinds
func lootNames() []string {
	return namesOf(component.LootSpecs[:], func(s component.LootSpec) string { return s.Name })
}

// styleNames are the code's materialize styles
func styleNames() []string {
	return namesOf(component.MaterializeStyles[:], func(s component.MaterializeStyle) string { return s.Name })
}

// Programmed is implemented by a payload naming a behavior program, which the
// behavior system drops when the scenario has no such program; named is false
// where the payload names none on purpose
type Programmed interface {
	NamedProgram() (name string, named bool)
}

// Faulted is implemented by a payload whose types hold more than its system runs: Fault
// says what of it no run takes, "" when one may. Its handler asks as well, of the map it
// runs on, since a variable or an origin sets a field after the load.
type Faulted interface {
	Fault() string
}

// AuthoredPayload makes event et's payload from raw, a table an author wrote, as
// names spell its enum fields and a program among the programs they hold, and as its
// system runs one (Faulted); a nil raw is the zero payload, and an event that carries
// no payload takes none
func AuthoredPayload(names *dialect.Names, et EventType, raw any) (any, error) {
	payload := NewPayloadStruct(et)
	switch {
	case payload == nil && raw != nil:
		return nil, fmt.Errorf("event '%s' carries no payload", GetEventName(et))
	case payload == nil:
		return nil, nil
	}
	if err := names.DecodeInto(raw, payload); err != nil {
		return nil, fmt.Errorf("payload for event '%s': %w", GetEventName(et), err)
	}
	if p, ok := payload.(Programmed); ok {
		if name, named := p.NamedProgram(); named {
			if s, ok := names.Value[component.SpeciesType](name); !ok || s < component.SpeciesDataFirst {
				return nil, fmt.Errorf("payload for event '%s': program %q is not one of the scenario's behavior programs",
					GetEventName(et), name)
			}
		}
	}
	if p, ok := payload.(Faulted); ok {
		if fault := p.Fault(); fault != "" {
			return nil, fmt.Errorf("payload for event '%s': %s", GetEventName(et), fault)
		}
	}
	return payload, nil
}

// codeNames are the names the code declares, which every scenario shares
var codeNames = sync.OnceValue(func() *dialect.Names {
	EnsureRegistry()
	events := make([]string, EventTypeCount)
	for et := range events {
		events[et] = GetEventName(EventType(et))
	}
	return dialect.NewNames().
		Enum[component.SpeciesType](component.SpeciesNames[:]...).
		Variant[component.SubType](component.SpeciesEye, component.EyeTypeNames[:]...).
		Variant[component.SubType](component.SpeciesTower, component.TowerTypeNames[:]...).
		Variant[component.BehaviorSignal](component.SpeciesNone).
		Enum[component.MapID]().
		Enum[component.LootType](lootNames()...).
		Enum[component.EyeType](component.EyeTypeNames[:]...).
		Enum[component.TowerType](component.TowerTypeNames[:]...).
		Enum[component.SquareKind](namesOf(component.SquareKinds[:], func(s component.SquareKindSpec) string { return s.Name })...).
		Enum[component.TargetType](component.TargetTypeNames[:]...).
		Enum[component.ParticleBehavior](component.ParticleBehaviorNames[:]...).
		Enum[component.DeathEffect](component.DeathEffectNames[:]...).
		Enum[component.EnergyDeltaType](component.EnergyDeltaNames[:]...).
		Enum[component.GlyphType](component.GlyphTypeNames[:]...).
		Enum[component.GlyphLevel](component.GlyphLevelNames[:]...).
		Enum[component.SplashFont](component.SplashFontNames[:]...).
		Enum[component.SplashEffect](component.SplashEffectNames[:]...).
		Enum[component.LightningColorType](component.LightningColorNames[:]...).
		Enum[component.MarkerShape](component.MarkerShapeNames[:]...).
		Enum[component.MarkerFade](component.MarkerFadeNames[:]...).
		Enum[component.SpawnType](styleNames()...).
		Enum[component.SpiritColor](component.SpiritColorNames[:]...).
		Mask[component.TracerDirection](component.TracerDirectionNames).
		Enum[component.WeaponType](namesOf(component.WeaponSpecs[:], func(s component.WeaponSpec) string { return s.Name })...).
		Enum[component.WeaponPalette](component.WeaponPaletteNames[:]...).
		Enum[component.PulseStyle](component.PulseStyleNames[:]...).
		Mask[component.WallBlockMask](component.WallBlockNames).
		Mask[terminal.Attr](component.WallAttrNames).
		Enum[component.BoxDrawStyle](component.BoxDrawStyleNames[:]...).
		Enum[component.Behavior](component.BehaviorNames[:]...).
		Enum[component.CombatAttackType](component.CombatAttackNames[:]...).
		Mask[component.CombatAttackMask](component.CombatAttackMaskNames).
		Enum[component.BoostKind](namesOf(component.BoostSpecs[:], func(s component.BoostSpec) string { return s.Name })...).
		Enum[core.GameMode](core.ModeNames[:]...).
		Enum[parameter.StatusKind](parameter.StatusKindNames[:]...).
		Enum[parameter.BinauralMode](parameter.BinauralModeNames[:]...).
		Enum[parameter.BinauralPreset](parameter.BinauralPresetNames()...).
		Mask[core.ModeMask](core.ModeMaskNames).
		Enum[AudioMuteToggleMode](muteToggleModeNames[:]...).
		Enum[InputSource](inputSourceNames[:]...).
		Enum[DeleteRangeType](deleteRangeNames[:]...).
		Enum[ExplosionType](namesOf(ExplosionSpecs[:], func(s ExplosionSpec) string { return s.Name })...).
		Enum[FuseEffect](fuseEffectNames[:]...).
		Enum[WallBatchCollisionMode](collisionModeNames[:]...).
		Enum[MapEdge](namesOf(mapEdgeSpecs[:], func(s mapEdgeSpec) string { return s.name })...).
		Enum[MapAnchor](mapAnchorNames[:]...).
		Enum[EventType](events...).
		Enum[model.InstrumentType](stringsOf(model.InstrumentCount)...).
		Enum[model.Intensity](stringsOf(model.IntensityCount)...)
})

// namesOf lists the name each row of a kind's table gives it
func namesOf[S any](rows []S, name func(S) string) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = name(row)
	}
	return out
}

// stringsOf lists the names an enum's String gives its values below count
func stringsOf[E interface {
	~int32
	fmt.Stringer
}](count E) []string {
	out := make([]string, count)
	for v := range count {
		out[v] = v.String()
	}
	return out
}
