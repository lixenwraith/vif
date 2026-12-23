package behavior

import (
	"fmt"
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// -schema reads each name's kind, the keys of its table and its args from Entries,
// listed kind by kind and name by name, and beside the verbs the bodies a prototype
// may name
func TestTheVocabularyListsEachNameWithItsKindKeysAndArgs(t *testing.T) {
	v := testVocabulary()
	v.Emit("EmitEvent", func(*dialect.Names, string, any, any) (func(*testCtx), error) { return nil, nil })
	var got []string
	for _, e := range v.Entries() {
		got = append(got, fmt.Sprintf("%s %s %v %v", e.Kind, e.Name, e.Keys, e.Args))
	}
	want := []string{
		"action CancelTelegraph [] []",
		"action EmitEvent [event payload origin] []",
		"action Materialize [payload] [{spawn string}]",
		"action StoreTarget [] []",
		"action Telegraph [payload] [{color string}]",
		"flag Enraged [] []",
		"flag Shielded [] []",
		"guard And [] [{guards array}]",
		"guard HitWall [] []",
		"guard Not [] [{guard table}]",
		"guard Or [] [{guards array}]",
		"guard Stunned [] []",
		"guard TargetDistance [] [{op op} {cells int}]",
		"probe ResolveTarget [] []",
		"sustained ChargeToStored [] []",
		"sustained Freeze [] []",
		"sustained Home [] []",
	}
	for _, name := range visual.BodyNames() {
		want = append(want, "body "+name+" [] []")
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("entries\n%q\nwant\n%q", got, want)
	}
}
