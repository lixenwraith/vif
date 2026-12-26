package component

import "github.com/lixenwraith/vmath/physics"

// KineticComponent provides a reusable kinematic container for entities requiring sub-cell motion
// Position is in cells, velocity in cells/sec, acceleration in cells/sec²
type KineticComponent struct {
	physics.Kinetic `in:"PreciseX, PreciseY: CellMin..CellMax; VelX, VelY, AccelX, AccelY: -SpeedMax..SpeedMax"`
}

// SpeedMax is past any speed or pull, tens of maps a second: what flies walks a step for
// each cell it crosses in a tick
const SpeedMax = 1e5
