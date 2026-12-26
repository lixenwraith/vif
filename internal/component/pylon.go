package component

// PylonComponent holds pylon-specific runtime state
// Pylon is a stationary ablative composite that acts as damage sponge
type PylonComponent struct {
	// Spawn parameters preserved for death event position
	SpawnX  int `in:"CellMin..CellMax"` // Center X
	SpawnY  int `in:"CellMin..CellMax"` // Center Y
	RadiusX int `in:"..parameter.MaxMapWidth/2"`
	RadiusY int `in:"..parameter.MaxMapHeight/2"`
	MinHP   int // HP at edge, preserved for renderer
	MaxHP   int // HP at center, preserved for renderer
}
