package resource

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/manifest"
)

// loadSystemsConfig writes a minimal machine config carrying the given
// [systems] and region tables, then loads it
func loadSystemsConfig(t *testing.T, body string) *fsm.Machine[*engine.World] {
	t.Helper()
	event.EnsureRegistry()

	path := filepath.Join(t.TempDir(), "scenario.toml")
	config := body + `
[states.Root]
transitions = []
`
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	m := fsm.NewMachine[*engine.World]()
	manifest.RegisterFSMComponents(m, component.Declared{})
	if err := fsm.LoadScenarioFromPath(m, path); err != nil {
		t.Fatalf("load config: %v", err)
	}
	return m
}

// TestCheckSystemsAcceptsIntactSet asserts a config disabling nothing required passes
func TestCheckSystemsAcceptsIntactSet(t *testing.T) {
	m := loadSystemsConfig(t, `
[systems]
disabled_systems = ["glyph","nugget","gold","audio","music"]

[regions.main]
initial = "Root"
`)
	if err := checkSystems(m); err != nil {
		t.Fatalf("checkSystems rejected an intact set: %v", err)
	}
}

// TestCheckSystemsRejectsDisabledRequirement asserts a global disable that
// strands a dependent is named, with both endpoints in the message
func TestCheckSystemsRejectsDisabledRequirement(t *testing.T) {
	m := loadSystemsConfig(t, `
[systems]
disabled_systems = ["death"]

[regions.main]
initial = "Root"
`)
	err := checkSystems(m)
	if err == nil {
		t.Fatal("checkSystems accepted a config disabling a required system")
	}
	for _, want := range []string{"[systems]", "combat requires death", "timer requires death"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message does not report %q:\n%v", want, err)
		}
	}
}

// TestCheckSystemsRejectsRegionDisabledRequirement asserts a per-region disable
// is caught and attributed to its region
func TestCheckSystemsRejectsRegionDisabledRequirement(t *testing.T) {
	m := loadSystemsConfig(t, `
[regions.main]
initial = "Root"
disabled_systems = ["composite"]
`)
	err := checkSystems(m)
	if err == nil {
		t.Fatal("checkSystems accepted a region disabling a required system")
	}
	if !strings.Contains(err.Error(), "region main: wall requires composite") {
		t.Errorf("message does not attribute the failure to its region:\n%v", err)
	}
}

// TestCheckSystemsAcceptsDependentDisabledToo asserts disabling both ends is
// legal: the dependency is only required by systems that remain enabled
func TestCheckSystemsAcceptsDependentDisabledToo(t *testing.T) {
	m := loadSystemsConfig(t, `
[regions.main]
initial = "Root"
disabled_systems = ["cursor","camera","energy","heat","shield","boost","weapon","typing","pickup","square","splash","motion_marker","missile","network"]
`)
	if err := checkSystems(m); err != nil {
		t.Fatalf("checkSystems rejected a self-consistent disable set: %v", err)
	}
}

// TestCheckSystemsHoldsOnlySystemsClosed asserts an only_systems list must name
// every system its members require, and passes once it does
func TestCheckSystemsHoldsOnlySystemsClosed(t *testing.T) {
	open := loadSystemsConfig(t, `
[systems]
only_systems = ["typing"]

[regions.main]
initial = "Root"
`)
	if err := checkSystems(open); err == nil || !strings.Contains(err.Error(), "[systems]: typing requires cursor") {
		t.Fatalf("an only_systems list missing a requirement: %v", err)
	}
	closed := loadSystemsConfig(t, `
[systems]
only_systems = ["cursor", "typing"]

[regions.main]
initial = "Root"
`)
	if err := checkSystems(closed); err != nil {
		t.Fatalf("checkSystems rejected a closed only_systems list: %v", err)
	}
}

// TestCheckSystemsLetsANarrowingListNameAContextSystem: behavior toggles as any
// system does, so an only_systems list names it to keep its data species running
func TestCheckSystemsLetsANarrowingListNameAContextSystem(t *testing.T) {
	m := loadSystemsConfig(t, `
[systems]
only_systems = ["behavior", "composite", "timer", "death"]

[regions.main]
initial = "Root"
`)
	if err := checkSystems(m); err != nil {
		t.Fatalf("checkSystems refused a list naming behavior: %v", err)
	}
}

// TestCheckSystemsHoldsRegionOnlySystemsClosed asserts a region's only_systems is
// judged alone, as the root's is, and attributed to its region
func TestCheckSystemsHoldsRegionOnlySystemsClosed(t *testing.T) {
	open := loadSystemsConfig(t, `
[regions.main]
initial = "Root"
[regions.puzzle]
only_systems = ["typing"]
`)
	if err := checkSystems(open); err == nil || !strings.Contains(err.Error(), "region puzzle: typing requires cursor") {
		t.Fatalf("a region's only_systems missing a requirement: %v", err)
	}
	closed := loadSystemsConfig(t, `
[regions.main]
initial = "Root"
[regions.puzzle]
only_systems = ["cursor", "typing"]
`)
	if err := checkSystems(closed); err != nil {
		t.Fatalf("checkSystems rejected a closed region only_systems list: %v", err)
	}
}

// TestCheckSystemsRejectsUnknownName asserts name validation still runs first,
// and that the message names the entry it rejected
func TestCheckSystemsRejectsUnknownName(t *testing.T) {
	m := loadSystemsConfig(t, `
[regions.main]
initial = "Root"
disabled_systems = ["timekeeper"]
`)
	err := checkSystems(m)
	if err == nil {
		t.Fatal("checkSystems accepted an unknown system name")
	}
	for _, want := range []string{"unknown system names", "region main: timekeeper"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message does not report %q:\n%v", want, err)
		}
	}
}
