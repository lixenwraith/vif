package membership

import "testing"

// TestAJoinedLinkNamesItsSession: the link a run shows for the session it joined is
// the address it dialed with the name the session goes by there, as the player was
// given it: a front door's link gains its name back, a WebSocket route's URL ends
// with it already, and a link that named none is the address alone.
func TestAJoinedLinkNamesItsSession(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ addr, name, want string }{
		{"vifs://lixen.com:7777", "0cd5aab472107869", "vifs://lixen.com:7777/0cd5aab472107869"},
		{"127.0.0.1:7777", "named", "127.0.0.1:7777/named"},
		{"wss://lixen.com/vif/ws/0cd5aab472107869", "0cd5aab472107869", "wss://lixen.com/vif/ws/0cd5aab472107869"},
		{"192.168.1.5:7777", "", "192.168.1.5:7777"},
	} {
		if got := joinedLink(tt.addr, tt.name); got != tt.want {
			t.Errorf("a join of %q named %q reads %q, want %q", tt.addr, tt.name, got, tt.want)
		}
	}
}
