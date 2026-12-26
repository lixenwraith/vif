package component

import (
	"time"
)

// HeatComponent tracks the heat state, and the burst meter a scenario spends, which
// heat gained and shield hits fill (parameter.BurstFull)
type HeatComponent struct {
	Current  int `in:"0.."`
	Overheat int `in:"0.."`
	Burst    int

	// Owed is a hit's heat past zero, which a heat gain pays before it raises heat:
	// never negative, nonzero only at zero heat, and kept past its tick only by a
	// defeated cursor, as EnergyComponent.Owed is
	Owed int

	// Ember state; EmberElapsed is the time since it lit or last burned heat
	EmberActive  bool
	EmberElapsed time.Duration
}
