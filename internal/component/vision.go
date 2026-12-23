package component

import (
	"time"

	"github.com/lixenwraith/color"
)

// VisionComponent is an image shown in a circle about a cell, on an entity of its
// own in the player domain: it opens from the middle out over In, stands Hold and
// burns away from the middle over Out, all three on its lifetime timer
type VisionComponent struct {
	Path          string // below a config root's image/
	X, Y          int
	Radius        float64 // columns; zero is the largest circle the view holds as it is drawn
	In, Hold, Out time.Duration
	Tint          color.RGB // the light of its rim and its fronts; zero is the image's own
}
