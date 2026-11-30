package visual

import (
	"testing"

	"github.com/lixenwraith/vif/internal/parameter"
)

// TestTheConsoleListsAnAnnouncementInTheBarsColor: an announcement reads in the
// console in the color the status line showed it in, truecolor and a text console's
// entry alike, and no other kind's message shares it.
func TestTheConsoleListsAnAnnouncementInTheBarsColor(t *testing.T) {
	if got := RgbConsoleKind[parameter.StatusAnnounce]; got != RgbStatusAnnounce {
		t.Fatalf("the console lists an announcement in %v, the bar shows it in %v", got, RgbStatusAnnounce)
	}
	if got := ConsoleKind256[parameter.StatusAnnounce]; got != StatusAnnounce256 {
		t.Fatalf("a text console lists an announcement in entry %d, its bar shows it in %d", got, StatusAnnounce256)
	}
	for kind := parameter.StatusNotice; kind < parameter.StatusKindCount; kind++ {
		if kind == parameter.StatusAnnounce {
			continue
		}
		if RgbConsoleKind[kind] == RgbStatusAnnounce || ConsoleKind256[kind] == StatusAnnounce256 {
			t.Errorf("a message of kind %s shares an announcement's color in the console", parameter.StatusKindNames[kind])
		}
	}
}
