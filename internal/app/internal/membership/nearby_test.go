package membership

import (
	"strings"
	"testing"

	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// TestAGameOfAnotherProtocolIsRefusedByItsBuild: a game found that speaks this build's
// protocol may be joined, and one of another is refused with the build it announced.
func TestAGameOfAnotherProtocolIsRefusedByItsBuild(t *testing.T) {
	f := link.Found{Beacon: link.Beacon{Protocol: network.ProtocolVersion, Build: "9.9"}}
	if err := (Control{}).NearbyError(f); err != nil {
		t.Fatalf("a game of this protocol is refused: %v", err)
	}
	f.Protocol++
	if err := (Control{}).NearbyError(f); err == nil || !strings.HasPrefix(err.Error(), "another build, vif 9.9 there") {
		t.Fatalf("a game of another protocol is answered with %v", err)
	}
}
