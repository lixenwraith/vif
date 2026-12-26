package component

import "time"

// EyeType identifies the visual and parametric variant
type EyeType uint8

const (
	EyeTypeVoid EyeType = iota
	EyeTypeFlame
	EyeTypeFrost
	EyeTypeStorm
	EyeTypeBlood
	EyeTypeGolden
	EyeTypeAbyss
	eyeTypeSentinel // unexported; equals parameter.EyeTypeCount
)

// EyeTypeNames are what a document calls each EyeType
var EyeTypeNames = [eyeTypeSentinel]string{
	EyeTypeVoid:   "void",
	EyeTypeFlame:  "flame",
	EyeTypeFrost:  "frost",
	EyeTypeStorm:  "storm",
	EyeTypeBlood:  "blood",
	EyeTypeGolden: "golden",
	EyeTypeAbyss:  "abyss",
}

// EyeComponent holds per-entity runtime state for eye composites
type EyeComponent struct {
	Type           EyeType `in:"..parameter.EyeTypeCount-1"`
	FrameIndex     int     `in:"0..1<<15-1"` // read modulo its look's frames
	FrameRemaining time.Duration
	// Dying latches an eye whose composite goes at the tick's settle: it steps no
	// more and is killed once, and keeps the look its death leaves
	Dying bool
}
