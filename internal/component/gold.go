package component

import "time"

// GoldComponent is a gold member's pickup time left: the work the shields that
// cover it still owe it, shared, so every cursor's adds up
type GoldComponent struct {
	Left time.Duration
}
