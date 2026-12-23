package visual

import "github.com/lixenwraith/color"

// A vision's edge, in shares of its circle's radius: its image fades out over
// VisionFade into what lies under it, taking up to VisionRim of its tint as it goes
const (
	VisionFade = 1.0 / 6
	VisionRim  = 0.75
)

// A vision burns away from its middle out, VisionRagged of a cell's turn drawn by
// noise in patches VisionPatch columns wide, so its edge eats out unevenly
const (
	VisionRagged = 0.45
	VisionPatch  = 7.0
)

// VisionLight is a flat step of the light a front leaves behind it: until Behind, in
// shares of the radius, the image goes By of the way to its tint, whitened by White
type VisionLight struct {
	Behind, By, White float64
}

// VisionOpening is the light the front a vision opens at leaves, VisionBurning that of
// the edge it burns away at, past whose last step nothing is left
var (
	VisionOpening = [...]VisionLight{
		{Behind: 0.07, By: 1, White: 0.8},
		{Behind: 0.14, By: 0.9, White: 0.25},
		{Behind: 0.23, By: 0.65, White: 0},
		{Behind: 0.33, By: 0.35, White: 0},
	}
	VisionBurning = [...]VisionLight{
		{Behind: 0.035, By: 0.55, White: 0},
		{Behind: 0.06, By: 1, White: 0.6},
		{Behind: 0.11, By: 1, White: 0},
	}
)

// RgbVisionWhite is what a front's light whitens toward
var RgbVisionWhite = color.White

// VisionInk256 is the share of a cell each of Density256Chars but the first inks, which
// a console mixes a foreground into a background with, and VisionGrain256 what a mix
// of two entries is charged of how far they stand apart (CIELAB), which its dots show
var VisionInk256 = [len(Density256Chars) - 1]float64{0.25, 0.5, 1}

const VisionGrain256 = 0.12
