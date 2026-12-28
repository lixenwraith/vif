package component

import "time"

// ControlKind is which producer on this instance drives a cursor. A bot is its
// own instance whose policy feeds the router, so it is ControlLocal there and
// ControlRemote everywhere else. Values are journaled in cursor spawn payloads.
type ControlKind uint8

const (
	ControlLocal  ControlKind = 0 // Intents through this instance's mode router
	ControlRemote ControlKind = 2 // Network peer
)

// CursorComponent marks an entity as a player cursor
type CursorComponent struct {
	// Slot is the roster index this cursor occupies
	Slot uint8 `in:"..parameter.MaxPlayers-1"`

	// Control identifies what drives this cursor
	Control ControlKind

	// PeerID names the remote owner when Control is ControlRemote
	PeerID uint32
	Holder uint32 // Participant whose process holds this bot; zero for independent players.
	Bot    bool   // A bot drives it: a held one, or the cursor of a run a graph plays.

	// Key is the public half of the participant key its participant comes back with
	// and signs under, which the roster a successor takes over reads from here. Name
	// is the account's, attested by the site's ticket; empty keeps the slot's label.
	Key  string
	Name string

	// Fusions are the species Shared sweeps elected it to land from its drains, a bit each
	// until a landing naming it spends one or its TimerDeadline passes; the second word holds
	// one asked again
	Fusions [2]uint64
}

// WraithComponent marks a cursor whose participant is away. It keeps its slot and is
// drawn at its cell, and it holds none of its playing set, so nothing in the world
// reaches it and it reaches nothing until its participant takes it back.
type WraithComponent struct {
	Waited time.Duration // game time since it turned; the authority drops it at WraithTimeout
	X, Y   int           // the cell it holds, -1 for a cursor off the map
}

// WraithStatsComponent is what a Wraith's cursor held as it turned, its owner's last
// committed sync, for the authority to give back with its place. Each instance keeps its
// own mirror's, a sync apart at most, so the comparison and the repair leave it out as
// they do the cells it was read off (D-13).
type WraithStatsComponent struct {
	Run       uint64 // the game it was held in (event.Stamp.Run)
	Energy    int64
	Heat      int
	HitPoints int
	Charges   [WeaponCount]int
}
