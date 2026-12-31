package parameter

// Navigation - Flow Field
const (
	// NavFlowMinTicksBetweenCompute is the cooldown, in game ticks, between flow field recomputes
	NavFlowMinTicksBetweenCompute = 5

	// NavFlowDirtyDistance is the target drift, in cells, that recomputes once the cooldown passes
	NavFlowDirtyDistance = 5

	// NavFlowSettleTicks is how long a smaller drift waits: a field a few cells off
	// still points the same way everywhere but beside the target, where sight takes over
	NavFlowSettleTicks = 20

	// NavLockHoldNum over NavLockHoldDen is the most a snake head's locked cursor may
	// be as a multiple of the nearest's distance and stay locked: a lock holds until
	// another route is over a third shorter
	NavLockHoldNum = 3
	NavLockHoldDen = 2

	// NavRouteRebuildInterval is minimum game ticks between gateway route graph
	// recomputes, unless the scenario's [navigation] route_rebuild_ticks sets another
	NavRouteRebuildInterval = 20

	// NavTicksMax is the most ticks a scenario's [navigation] setting names, a minute's
	NavTicksMax = 1200

	// NavCorneringBrake is the drag multiplier per unit of turn severity
	NavCorneringBrake = 0.8
	// NavCorneringBase is what TurnSeverity reads a heading against: severity is
	// this minus the cosine of the turn, so a steering actor always drags, at
	// twice NavCorneringBrake heading straight at its target and four times
	// heading away. Below 1 it would gate the brake instead.
	NavCorneringBase = 3.0
	// NavFlowLookaheadDefault is flow-field target lookahead (cells)
	NavFlowLookaheadDefault = 12.0

	// MaxTargetsPerGroup is the most targets one group holds, the player cap so
	// the cursor group holds every cursor
	MaxTargetsPerGroup = MaxPlayers
)

// Navigation - Flee. Distances are a field's, weighted by the cell aspect: a column
// is 10 and, at the reference 2:1 cell, a row 20.
const (
	// NavFleeReach is how far a fleeing body's search looks for a cell to head
	// for: 40 columns or 20 rows, the way round walls counted
	NavFleeReach = 400

	// NavFleeWeight is how many thousandths of a unit of the way there one unit of
	// a cell's distance from the cursors is worth: at 2000 a cell a column further
	// from them is worth two columns more of running
	NavFleeWeight = 2000

	// NavFleeUnreached is the distance from the cursors a cell their field does not
	// reach counts at: the reach's, as far as a search sees
	NavFleeUnreached = NavFleeReach

	// NavFleeBand is how far below the best a cell may score and still be drawn as
	// the next goal, the pull that keeps a fleeing body's runs from repeating
	NavFleeBand = 120

	// NavFleeSwitch is how far below the best its goal may fall, the cursors closing
	// on it, before a fleeing body draws another
	NavFleeSwitch = 150

	// NavFleeAhead is how far along its way a fleeing body steers at, so it rounds a
	// corner on the way instead of cutting it
	NavFleeAhead = 40

	// NavFleeArrive is how near its goal a fleeing body draws the next
	NavFleeArrive = 30

	// NavFleeDwellMin and NavFleeDwellMax bound the ticks a fleeing body keeps a goal
	// before it draws another however the cursors move, drawn per goal: a run
	// turning every second or two is what reads as erratic
	NavFleeDwellMin = 16
	NavFleeDwellMax = 40

	// NavRoamReach is how far a roaming body's search looks for a cell to head for,
	// and NavRoamBand how far short of the farthest it finds one may lie and still
	// be drawn: the far half, so a roam strides across a map and not about a spot
	NavRoamReach = 1000
	NavRoamBand  = NavRoamReach / 2

	// NavRoamDwell is the ticks a roaming body keeps a goal it has not reached
	// before it draws another
	NavRoamDwell = 600
)
