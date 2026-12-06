package component

// EnergyComponent holds a cursor's energy and the damage past zero it still owes
type EnergyComponent struct {
	Current int64

	// Owed is damage past zero, a drain's past zero energy and a hit's past zero heat
	// at its drain, which a gain pays before it raises energy: never negative,
	// nonzero only at zero energy, and kept past its tick only by a defeated cursor
	// (gameplay.md §5)
	Owed int64
}

// EnergyDeltaType identifies type of energy modification that should be applied
type EnergyDeltaType int

const (
	EnergyDeltaPenalty EnergyDeltaType = iota // Moves magnitude toward zero and clamps there
	EnergyDeltaReward                         // Grows magnitude without changing polarity
	EnergyDeltaSpend                          // Moves toward zero; an oversized spend can cross it
	EnergyDeltaPassive                        // Penalty that bypasses protection and clamps at zero
)

// EnergyDeltaNames are what a document calls each EnergyDeltaType
var EnergyDeltaNames = [...]string{
	EnergyDeltaPenalty: "penalty",
	EnergyDeltaReward:  "reward",
	EnergyDeltaSpend:   "spend",
	EnergyDeltaPassive: "passive",
}
