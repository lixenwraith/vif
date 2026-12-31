package component

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// LootType names one loot kind: the code's, which LootSpecs holds, then those a
// scenario declares (LootSet.Kinds) from LootCount in sorted-name order
type LootType uint8

const (
	LootRod LootType = iota
	LootLauncher
	LootDisruptor
	LootHeat
	LootEnergy
	LootTurret
	LootEmitter
	LootGun
	LootGale
	LootBlade
	LootQuad
	LootChain
	LootSweep
	LootCount // the code's kinds; a scenario's follow
)

// LootMax bounds a session's kinds, so every table indexed by LootType holds LootMax rows
const LootMax = LootCount + parameter.LootKindsMax

// RewardType is what collecting a loot kind changes
type RewardType uint8

const (
	RewardNone RewardType = iota
	RewardWeapon
	RewardHeat
	RewardEnergy
	RewardBoost
)

// RewardNames are the rewards a scenario's kind may grant, none naming RewardNone
var RewardNames = [...]string{RewardNone: "", RewardWeapon: "weapon", RewardHeat: "heat", RewardEnergy: "energy", RewardBoost: "boost"}

// LootSpec is one loot kind: the name a document calls it by, its reward, a charge
// of Weapon, Delta heat or energy, or Boost lit, and its Life, how long a still drop
// lies uncollected before it blows up, 0 for as long as it takes
type LootSpec struct {
	Name   string
	Reward RewardType
	Weapon WeaponType
	Boost  BoostKind
	Delta  int
	Life   time.Duration
}

// LootSpecs is indexed by LootType
var LootSpecs = [LootCount]LootSpec{
	LootRod:       {Name: "rod", Reward: RewardWeapon, Weapon: WeaponRod},
	LootLauncher:  {Name: "launcher", Reward: RewardWeapon, Weapon: WeaponLauncher},
	LootDisruptor: {Name: "disruptor", Reward: RewardWeapon, Weapon: WeaponDisruptor},
	LootHeat:      {Name: "heat", Reward: RewardHeat, Delta: parameter.LootHeatRewardValue},
	LootEnergy:    {Name: "energy", Reward: RewardEnergy, Delta: parameter.LootEnergyRewardValue},
	LootTurret:    {Name: "turret", Reward: RewardWeapon, Weapon: WeaponTurret},
	LootEmitter:   {Name: "emitter", Reward: RewardWeapon, Weapon: WeaponEmitter},
	LootGun:       {Name: "gun", Reward: RewardWeapon, Weapon: WeaponGun},
	LootGale:      {Name: "gale", Reward: RewardBoost, Boost: BoostGale, Life: parameter.LootBoostLife},
	LootBlade:     {Name: "blade", Reward: RewardBoost, Boost: BoostBlade, Life: parameter.LootBoostLife},
	LootQuad:      {Name: "quad", Reward: RewardBoost, Boost: BoostQuad, Life: parameter.LootBoostLife},
	LootChain:     {Name: "chain", Reward: RewardBoost, Boost: BoostChain, Life: parameter.LootBoostLife},
	LootSweep:     {Name: "sweep", Reward: RewardBoost, Boost: BoostSweep, Life: parameter.LootBoostLife},
}

// LootLook is how a drop shows: its rune in Color within a shield glowing Glow
type LootLook struct {
	Rune  rune
	Color color.RGB
	Glow  color.RGB
}

// LootKind is a loot kind whole: what collecting it grants and how a drop of it
// looks. A kind with a Sound sounds it from the way to where a drop set out, a
// Hidden one is seen only in its flashes, as it is collected and, a Twinkle one,
// along its flight, and Speed is how many times as fast a drop of it flies.
type LootKind struct {
	LootSpec
	Look    LootLook
	Sound   string
	Hidden  bool
	Twinkle bool
	Speed   float64
}

// DropEntry is one loot kind a tier can roll
type DropEntry struct {
	Loot          LootType
	BaseRate      float64
	Count         int // items dropped on success (0 treated as 1)
	FallbackCount int // added to every later non-unique tier when its unique tier skips every entry
}

// DropTier is one roll among its entries. A unique tier skips the weapons a cursor
// holds at full charge and any kind it already has in flight.
type DropTier struct {
	Entries []DropEntry
	Unique  bool
}

// DropKiller is whose kill rolls a drop table
type DropKiller uint8

const (
	DropKillerAny    DropKiller = iota // any kill, a player's or none's
	DropKillerPlayer                   // a kill a cursor dealt, KillerEntity set
)

// DropKillerNames are a table's killer keys, DropKillerAny's also the default
var DropKillerNames = [...]string{DropKillerAny: "any", DropKillerPlayer: "player"}

// DropTable is what a kill rolls: its tiers in order, when its killer qualifies,
// and whether its drops stay where they fall, neither bursting nor homing
type DropTable struct {
	Tiers  []DropTier
	Killer DropKiller
	Still  bool
}

// LootSet is the loot a scenario declares: its kinds, LootCount onward in
// sorted-name order, its drop tables by name, one named for a code species
// replacing that species' table, and the code kinds the code species' own tables
// leave out
type LootSet struct {
	Kinds    []LootKind
	Tables   map[string]DropTable
	Withheld [LootCount]bool
}

// Names lists the set's kinds in LootType order
func (s *LootSet) Names() []string {
	names := make([]string, len(s.Kinds))
	for i := range s.Kinds {
		names[i] = s.Kinds[i].Name
	}
	return names
}

// Rise is a sounding drop's pitch in semitones: the share of its owner's route it
// has covered, of LootSoundRise
func (l *LootComponent) Rise() float64 {
	if l.Route <= 0 {
		return 0
	}
	return parameter.LootSoundRise * max(0, 1-float64(l.Left)/float64(l.Route))
}

// LootComponent represents a collectible loot drop entity
type LootComponent struct {
	Type LootType
	Look LootLook // its kind's, carried so a drop draws from itself alone

	// Owner is the cursor this drop belongs to; loot is personal
	Owner core.Entity

	// A still drop stays where it lands instead of homing on its owner. Return is
	// how long one collected stays off the map before it comes back to its cell, 0
	// for never, and Away the time left until it does.
	Still  bool
	Return time.Duration
	Away   time.Duration

	// FlowX, FlowY are the way its owner's field led when the drop, out of sight,
	// last read it, held until it reads again; zero homes on the owner
	FlowX, FlowY float64

	// A sounding drop's flight since it last sounded, its owner's route from where
	// it first sounded, which its pitch rises over, and what was left of it when it
	// last read it; zero before it has sounded
	Sounded     time.Duration
	Route, Left int

	// Where it set out, which a sounding drop is heard from, and the way its last
	// tick's flight went, which a twinkling drop blinks at a turn of
	FromX, FromY int
	WayX, WayY   int
}
