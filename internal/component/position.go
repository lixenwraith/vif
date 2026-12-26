package component

import (
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/position"
)

// PositionComponent is an entity's cell, the position package's point: a column,
// a row and, in a volume, a layer
type PositionComponent = position.Point

// CellMin and CellMax bound a cell or a point a component holds, on either axis: a
// map short of the first cell and one past the last, as a body reaches past an edge
// and a map shrinks under what stands on it.
const (
	CellMin = -max(parameter.MaxMapWidth, parameter.MaxMapHeight)
	CellMax = 2 * max(parameter.MaxMapWidth, parameter.MaxMapHeight)
)

// ClampCell is the column or row a component may hold nearest v
func ClampCell(v int) int { return min(max(v, CellMin), CellMax) }
