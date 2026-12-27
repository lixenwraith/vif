package resource

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/parameter"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/content"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/paths"
)

// writeScenario lays down a two-file scenario under dir and returns its root.
func writeScenario(t *testing.T, dir, regionBody string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entry := "description = \"A portable test scenario.\"\n[regions.main]\nfile = \"main.toml\"\n"
	for name, body := range map[string]string{"scenario.toml": entry, "main.toml": regionBody} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const scenarioRegion = "[states.MainStart]\nparent = \"Root\"\n"

// TestDigestFollowsContentNotLocation is the rule the digest exists for: two roots
// holding the same bytes are the same scenario however they are named or reached,
// and one changed byte is a different one. It is what a join is refused on.
func TestDigestFollowsContentNotLocation(t *testing.T) {
	base := t.TempDir()
	here := writeScenario(t, filepath.Join(base, "one", "scenario", "fighter"), scenarioRegion)
	there := writeScenario(t, filepath.Join(base, "two", "scenario", "renamed"), scenarioRegion)
	edited := writeScenario(t, filepath.Join(base, "three", "scenario", "fighter"),
		scenarioRegion+"\n[states.MainOther]\nparent = \"Root\"\n")

	a, b, c := read(t, here), read(t, there), read(t, edited)
	if a.Digest() != b.Digest() {
		t.Errorf("same bytes under different names digest differently:\n  %s\n  %s", a.Digest(), b.Digest())
	}
	if a.Name != "fighter" || b.Name != "renamed" {
		t.Errorf("names = %q and %q; want the containing directory", a.Name, b.Name)
	}
	if a.Digest() == c.Digest() {
		t.Error("an edited scenario kept its digest")
	}
}

// TestCanonicalFormRoundTrips covers what a transfer will depend on: the bytes a
// digest is taken over rebuild the same scenario, and a corrupted body is refused
// rather than loaded as a shorter one.
func TestCanonicalFormRoundTrips(t *testing.T) {
	src := read(t, writeScenario(t, filepath.Join(t.TempDir(), "scenario", "td"), scenarioRegion))

	back, err := UnmarshalScenario(src.Name, src.Marshal())
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Digest() != src.Digest() || back.Entry() != src.Entry() || back.Files() != src.Files() ||
		back.Description != "A portable test scenario." {
		t.Fatalf("round trip lost identity: %+v", back)
	}
	body, err := fs.ReadFile(back.FS(), "main.toml")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(string(body), "MainStart") {
		t.Errorf("round-tripped region body = %q", body)
	}

	truncated := src.Marshal()
	if _, err := UnmarshalScenario(src.Name, truncated[:len(truncated)-4]); err == nil {
		t.Error("a truncated body was accepted")
	}
	if _, err := UnmarshalScenario(src.Name, append(src.Marshal(), 0)); err == nil {
		t.Error("a body with trailing bytes was accepted")
	}
}

// TestMacroFilesAreScenarioFiles: a library the regions expand against is part of
// what the digest covers and a transfer carries. Were it not, two peers holding
// different libraries would agree on a digest and simulate different graphs.
func TestMacroFilesAreScenarioFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scenario", "lib")
	writeScenario(t, dir, "[states]\nMainStart = { macro = \"Wait\", next = \"MainStart\" }\n")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("scenario.toml", "macro_files = [\"macros.toml\"]\n[regions.main]\ninitial = \"MainStart\"\nfile = \"main.toml\"\n")
	library := "[macros.Wait]\nparams = { next = \"string\" }\nbody = { transitions = [{ trigger = \"Tick\", target = \"${next}\" }] }\n"
	write("macros.toml", library)

	before := read(t, dir)
	if before.Files() != 3 {
		t.Fatalf("scenario holds %d files, want the entry, the region and the library", before.Files())
	}
	merged, err := fsm.ResolveScenario(before.FS(), before.Entry())
	if err != nil {
		t.Fatalf("resolve from the held copy: %v", err)
	}
	var doc fsm.ScenarioDoc
	if err := toml.Decode(merged, &doc); err != nil || doc.States["MainStart"].Transitions[0].Target != "MainStart" {
		t.Fatalf("expanded state = %+v, %v", doc.States["MainStart"], err)
	}

	write("macros.toml", strings.Replace(library, "Tick", "EventGameResetRequest", 1))
	if read(t, dir).Digest() == before.Digest() {
		t.Error("an edited macro file kept the scenario's digest")
	}
}

// TestAScenariosMacrosAreCheckedWholeWhenRead: a macro file holds macros alone,
// and once every file's are read, what each macro invokes by name is checked,
// though no state places it and whichever file defines the macro it names. A
// fault in a definition names the file that holds it and its path there, and a
// name two files define names both.
func TestAScenariosMacrosAreCheckedWholeWhenRead(t *testing.T) {
	const wait = "[macros.Wait]\nparams = { next = \"string\" }\n" +
		"body = { transitions = [{ macro = \"Edge\", to = \"${next}\" }] }\n"
	const edge = "[macros.Edge]\nparams = { to = \"string\" }\nbody = { trigger = \"Tick\", target = \"${to}\" }\n"
	for name, tc := range map[string]struct{ library, entry, want string }{
		"a macro the entry defines, invoked by a file read first": {wait, edge, ""},
		"a key beside a macro file's macros":                      {"spare = 1\n" + wait, edge, "macro file 'macros.toml' contains unexpected key 'spare'"},
		"a macro no file defines, in a block no file places":      {wait, "", `'scenario.toml': macros.toml: macros.Wait.body.transitions[0]: unknown macro "Edge"`},
		"a macro two files define":                                {wait, wait, `'scenario.toml': scenario.toml: macros.Wait: defined twice, first in macros.toml`},
	} {
		files := fstest.MapFS{
			"scenario.toml": {Data: []byte("macro_files = [\"macros.toml\"]\n" + tc.entry + "[regions.main]\nfile = \"main.toml\"\n")},
			"macros.toml":   {Data: []byte(tc.library)},
			"main.toml":     {Data: []byte(scenarioRegion)},
		}
		_, err := fsm.ResolveScenario(files, "scenario.toml")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}

// TestAScenariosFilesSpendOneBudget: the bound on the values an expansion writes
// is the scenario's, so region files that each expand within it are refused once
// they pass it together
func TestAScenariosFilesSpendOneBudget(t *testing.T) {
	row := "[macros.Row]\nparams = { i = \"int\" }\nbody = [\"${i}\"" + strings.Repeat(", 0", 999) + "]\n"
	each := strings.TrimSuffix(strings.Repeat("0, ", 100), ", ")
	resolve := func(regions ...string) error {
		files := fstest.MapFS{}
		entry := row
		for _, r := range regions {
			entry += "[regions." + r + "]\nfile = \"" + r + ".toml\"\n"
			files[r+".toml"] = &fstest.MapFile{Data: []byte(
				"[states." + r + "]\nfill = [{ macro = \"Row\", each = { i = [" + each + "] } }]\n")}
		}
		files["scenario.toml"] = &fstest.MapFile{Data: []byte(entry)}
		_, err := fsm.ResolveScenario(files, "scenario.toml")
		return err
	}
	if err := resolve("a", "b"); err != nil {
		t.Fatalf("two files of 100,000 values each: %v", err)
	}
	if err := resolve("a", "b", "c"); err == nil || !strings.Contains(err.Error(), "expansion exceeds 262144 values") {
		t.Fatalf("three files of 100,000 values each: %v, want the scenario's budget passed", err)
	}
}

// TestAScenariosReadersShareNoDocument: a scenario resolves its document once, and a
// reader of its programs, its loot or the whole takes a copy, so one that rewrites
// what it was handed leaves the next reader's as its files resolve, for a scenario
// read from a root and one read back from its canonical form.
func TestAScenariosReadersShareNoDocument(t *testing.T) {
	dir := writeScenario(t, filepath.Join(t.TempDir(), "scenario", "arena"), scenarioRegion)
	entry := "[regions.main]\nfile = \"main.toml\"\n[loot]\ngem = { glyph = \"g\" }\n" +
		"[behaviors.warden]\ninitial = \"Idle\"\n[behaviors.warden.states.Idle]\n"
	if err := os.WriteFile(filepath.Join(dir, "scenario.toml"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	held := read(t, dir)
	back, err := UnmarshalScenario(held.Name, held.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	want, err := fsm.ResolveScenario(held.FS(), held.Entry())
	if err != nil {
		t.Fatal(err)
	}
	warden := want["behaviors"].(map[string]any)["warden"]
	for name, sc := range map[string]Scenario{"read": held, "read back": back} {
		for range 2 {
			programs, _ := sc.Behaviors()
			loot, _ := sc.Loot()
			doc, err := sc.Document()
			if err != nil || !reflect.DeepEqual(doc, want) || !reflect.DeepEqual(programs["warden"], warden) ||
				!reflect.DeepEqual(loot["loot"], want["loot"]) {
				t.Fatalf("%s: a reader was handed %v, %v and %v, err %v; want what its files resolve to", name, doc, programs, loot, err)
			}
			programs["warden"]["initial"] = "Gone"
			loot["loot"].(map[string]any)["gem"] = nil
			delete(doc["regions"].(map[string]any), "main")
		}
	}
}

// TestABehaviorProgramIsAScenarioFile: a program file is carried and digested as a
// region file is, expands against the entry's macros, and reads as the same
// program written inline; the machine leaves the table to its embedder
func TestABehaviorProgramIsAScenarioFile(t *testing.T) {
	dir := writeScenario(t, filepath.Join(t.TempDir(), "scenario", "arena"), scenarioRegion)
	write := func(name, body string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program := "initial = \"Idle\"\n[states]\nIdle = { macro = \"Still\" }\n"
	write("behavior/warden.toml", program)
	write("scenario.toml", "[macros.Still]\nbody = { on_update = [{ action = \"Freeze\" }] }\n"+
		"[regions.main]\nfile = \"main.toml\"\n"+
		"[behaviors]\nwarden = { file = \"behavior/warden.toml\" }\n"+
		"[behaviors.inline]\n"+strings.Replace(program, "[states]", "[behaviors.inline.states]", 1))

	before := read(t, dir)
	if before.Files() != 3 {
		t.Fatalf("scenario holds %d files, want the entry, the region and the program", before.Files())
	}
	programs, err := before.Behaviors()
	if err != nil {
		t.Fatal(err)
	}
	states, _ := programs["warden"]["states"].(map[string]any)
	if _, expanded := states["Idle"].(map[string]any)["on_update"]; !expanded || !reflect.DeepEqual(programs["warden"], programs["inline"]) {
		t.Fatalf("programs %v", programs)
	}
	if err := fsm.LoadScenarioFromFS(fsm.NewMachine[int](), before.FS(), before.Entry()); err != nil {
		t.Fatalf("machine load: %v", err)
	}

	write("behavior/warden.toml", strings.Replace(program, "Idle", "Rest", 2))
	if read(t, dir).Digest() == before.Digest() {
		t.Error("an edited program kept the scenario's digest")
	}
}

// TestABehaviorTableNamesAFileOrIsTheProgram: a table naming a file holds nothing
// else, so no key beside file is silently dropped
func TestABehaviorTableNamesAFileOrIsTheProgram(t *testing.T) {
	for program, want := range map[string]string{
		`{ file = 3 }`:                          "behavior 'warden': file must be a string",
		`{ file = "w.toml", initial = "Roam" }`: "behavior 'warden': file must be the table's only key",
	} {
		entry := "[regions.main]\nfile = \"main.toml\"\n[behaviors]\nwarden = " + program + "\n"
		fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
		if _, err := ReadScenario("arena", fsys, "scenario.toml"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", program, err, want)
		}
	}
}

// wisp is the least program that compiles: one cell standing still
const wisp = "initial = \"Idle\"\n" +
	"[prototype]\nwidth = 1\nheight = 1\nheader = { x = 0, y = 0 }\nhp = 1\ncombat = \"swarm\"\nframes = [{ glyphs = [\"o\"] }]\n" +
	"[states.Idle]\non_update = [{ action = \"Freeze\" }]\n"

// writePrograms lays down a scenario whose entry names each program's file
func writePrograms(t *testing.T, programs map[string]string) string {
	t.Helper()
	dir := writeScenario(t, filepath.Join(t.TempDir(), "scenario", "arena"), scenarioRegion)
	entry := "[regions.main]\nfile = \"main.toml\"\n[behaviors]\n"
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		path := filepath.Join(dir, "behavior", name+".toml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(programs[name]), 0o600); err != nil {
			t.Fatal(err)
		}
		entry += name + " = { file = \"behavior/" + name + ".toml\" }\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "scenario.toml"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestAProgramThatDoesNotCompileFailsTheScenario: validation compiles every program
// against the game's verbs, so -check and a scenario change refuse it, naming its
// place, before anything is torn down
func TestAProgramThatDoesNotCompileFailsTheScenario(t *testing.T) {
	over := map[string]string{}
	for i := range parameter.BehaviorProgramsMax + 1 {
		over[fmt.Sprintf("wisp%d", i)] = wisp
	}
	for name, tc := range map[string]struct {
		programs map[string]string
		want     string
	}{
		"misspelled verb": {map[string]string{"wisp": strings.Replace(wisp, "Freeze", "Freez", 1)},
			"scenario arena: behavior/wisp.toml: states.Idle.on_update[0]: unknown sustained action 'Freez'"},
		"one program too many": {over, fmt.Sprintf("scenario arena: scenario.toml: behaviors: %d behavior programs, at most %d",
			parameter.BehaviorProgramsMax+1, parameter.BehaviorProgramsMax)},
	} {
		if _, err := ValidateScenario(Options{Scenario: writePrograms(t, tc.programs)}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}

// TestValidationReportsEveryStagesFaultInTheFileThatWroteIt: the programs, the
// machine and the systems are each checked whatever the others found, and a fault
// names its file and its path as that file writes it, an index counting what an
// invocation wrote as the one element written and a path ending at an invocation:
// for a key an expand gave, the one of its invocations that wrote the key
func TestValidationReportsEveryStagesFaultInTheFileThatWroteIt(t *testing.T) {
	dir := writePrograms(t, map[string]string{"wisp": strings.Replace(wisp, "Freeze", "Freez", 1)})
	entry := "[macros.Pair]\nparams = { e = \"string\" }\n" +
		"body = [{ action = \"EmitEvent\", event = \"${e}\" }, { action = \"EmitEvent\", event = \"${e}\" }]\n" +
		"[macros.Hop]\nbody = { trigger = \"Tick\", target = \"MainStart\", actions = [{ action = \"Bogus\" }] }\n" +
		"[macros.Side]\nbody = { MainSide = { parent = \"Root\" } }\n" +
		"[macros.Leave]\nbody = { MainSide = { on_exit = [{ action = \"Vanish\" }] } }\n" +
		"[regions.main]\nfile = \"main.toml\"\nenabled_systems = [\"timekeeper\"]\n" +
		"[behaviors]\nwisp = { file = \"behavior/wisp.toml\" }\n"
	region := "[states]\nexpand = [{ macro = \"Side\" }, { macro = \"Leave\" }]\n" + scenarioRegion + "on_enter = [\n" +
		"    { macro = \"Pair\", each = { e = [\"EventDrainPause\", \"EventDrainResume\"] } },\n" +
		"    { action = \"Frobnicate\" },\n]\ntransitions = [{ macro = \"Hop\" }]\n"
	for name, body := range map[string]string{"scenario.toml": entry, "main.toml": region} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ValidateScenario(Options{Scenario: dir})
	want := "scenario arena: behavior/wisp.toml: states.Idle.on_update[0]: unknown sustained action 'Freez'\n" +
		"main.toml: states.expand[1]: unknown action function 'Vanish'\n" +
		"main.toml: states.MainStart.on_enter[1]: unknown action function 'Frobnicate'\n" +
		"main.toml: states.MainStart.transitions[0]: unknown action function 'Bogus'\n" +
		"scenario.toml: regions.main.enabled_systems[0]: unknown system \"timekeeper\""
	if err == nil || err.Error() != want {
		t.Fatalf("error:\n%v\nwant:\n%s", err, want)
	}
}

// TestAPayloadNoRunTakesFailsTheScenario: validation holds an emit's payload to what the
// system answering it runs on some map, where the scenario writes it, so -check names it;
// what a variable or an origin sets later is its handler's to refuse.
func TestAPayloadNoRunTakesFailsTheScenario(t *testing.T) {
	for emit, want := range map[string]string{
		`event = "EventMissileSpawnRequest", payload = { count = 1, targets = [1] }`:                                                                            "targets are named with no hit_entities",
		`event = "EventMissileSpawnRequest", payload = { count = 21, targets = [1], hit_entities = [1] }`:                                                       "count 21 is over the 20 a volley holds",
		`event = "EventMazeSpawnRequest", payload = { cell_width = 5, cell_height = 3, rooms = [{ center_x = 2000, center_y = 5 }] }`:                           "a room's middle at 2000, 5 is off the map",
		`event = "EventMazeSpawnRequest", payload = { cell_width = 5, cell_height = 3, rooms = [{ width = 2001 }] }`:                                            "a room 2001 by 0 is larger than any map",
		`event = "EventRouteGraphRequest", payload = { footprint = { width = 3, height = 2, header_x = 3 } }`:                                                   "a footprint 3 by 2 with its header at 3, 0 is no body's",
		`event = "EventParticleSpawnOne", payload = { behavior = "decay", x = 5, y = -2000 }`:                                                                   "cell 5, -2000 is off every map",
		`event = "EventMissileSpawnRequest", payload = { count = 20, targets = [1], hit_entities = [1] }`:                                                       "",
		`event = "EventMazeSpawnRequest", payload = { cell_width = 5, cell_height = 3, rooms = [{ width = 15 }] }, payload_vars = { "rooms.0.center_x" = "v" }`: "",
		`event = "EventRouteGraphRequest"`: "",
		`event = "EventParticleSpawnOne", payload = { behavior = "decay", x = -5, y = 0 }, origin = "right"`: "",
	} {
		dir := writeScenario(t, filepath.Join(t.TempDir(), "scenario", "arena"), scenarioRegion+"on_enter = [{ action = \"EmitEvent\", "+emit+" }]\n")
		_, err := ValidateScenario(Options{Scenario: dir})
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", emit, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), "main.toml: states.MainStart.on_enter[0]") || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error %v, want %q placed in its file", emit, err, want)
		}
	}
}

// TestCheckReportsTheProgramsLootAndMapsItCompiled: a scenario declaring none says
// so, and a map kept in a file is a scenario file as a program's is
func TestCheckReportsTheProgramsLootAndMapsItCompiled(t *testing.T) {
	looted := writePrograms(t, map[string]string{"wisp": strings.Replace(wisp, "hp = 1", "hp = 1\ndrops = \"spark\"", 1)})
	entry, err := os.OpenFile(filepath.Join(looted, "scenario.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = entry.WriteString("[loot.ember]\nrune = \"e\"\ncolor = {}\nglow = {}\nreward = \"heat\"\ndelta = 1\n" +
		"[drops.spark]\ntiers = [{ entries = [{ loot = \"ember\", rate = 1.0 }] }]\n" +
		"[maps]\nrank = { file = \"rank.toml\" }\n")
	err = errors.Join(err, entry.Close(), os.WriteFile(filepath.Join(looted, "rank.toml"),
		[]byte("legend = { w = { program = \"wisp\" } }\nrows = [\"w w\"]\n"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if n := read(t, looted).Files(); n != 4 {
		t.Fatalf("the scenario holds %d files, want its map among the entry, the region and the program", n)
	}
	for want, dir := range map[string]string{
		"behaviors ok: 2 (spark, wisp)\nloot ok: 0\ndrops ok: 0\nmaps ok: 0\n":                 writePrograms(t, map[string]string{"spark": wisp, "wisp": wisp}),
		"behaviors ok: 0\nloot ok: 0\ndrops ok: 0\nmaps ok: 0\n":                               writeScenario(t, filepath.Join(t.TempDir(), "scenario", "plain"), scenarioRegion),
		"behaviors ok: 1 (wisp)\nloot ok: 1 (ember)\ndrops ok: 1 (spark)\nmaps ok: 1 (rank)\n": looted,
	} {
		var out strings.Builder
		if _, err := checkScenario(Options{Scenario: dir}, &out); err != nil || !strings.HasSuffix(out.String(), want) {
			t.Errorf("check printed %q, %v; want it to end %q", out.String(), err, want)
		}
	}
}

// TestASavedDownloadIsFoundByItsDigestUntilEdited: a scenario saved in the
// downloads, nested files and all, is found by its digest and by no other; once the
// player edits it, it answers no join, and a later save leaves the edit standing.
func TestASavedDownloadIsFoundByItsDigestUntilEdited(t *testing.T) {
	sc := read(t, writePrograms(t, map[string]string{"scout": "[prototype]\n"}))
	dir := filepath.Join(t.TempDir(), "downloads")
	at, err := SaveDownload(dir, sc)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := FindDownload(dir, sc.Digest()); !ok || got.Digest() != sc.Digest() || got.Files() != sc.Files() {
		t.Fatalf("the saved scenario was not found by its digest: %t, %d files", ok, got.Files())
	}
	if _, ok := FindDownload(dir, strings.Repeat("0", len(sc.Digest()))); ok {
		t.Fatal("a download answered another digest")
	}
	edited := filepath.Join(at, "main.toml")
	if err := os.WriteFile(edited, []byte(scenarioRegion+"# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := FindDownload(dir, sc.Digest()); ok {
		t.Fatal("an edited download answered the digest it was saved under")
	}
	if _, err := SaveDownload(dir, sc); err == nil {
		t.Fatal("a save over an edited download succeeded")
	}
	if body, _ := os.ReadFile(edited); !strings.Contains(string(body), "# mine") {
		t.Fatal("a save replaced the player's edit")
	}
}

// TestNoNameAHostSendsLeavesTheDownloads: a download is named for its scenario and
// digest whatever name its host sent, so none climbs out of the directory, hides,
// reads as a flag, or takes a name the player's own scenarios could have.
func TestNoNameAHostSendsLeavesTheDownloads(t *testing.T) {
	sc := read(t, writeScenario(t, filepath.Join(t.TempDir(), "td"), scenarioRegion))
	dir := t.TempDir()
	safe := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,47}-` + sc.Short() + `$`)
	for name, want := range map[string]string{
		"../../escape": "escape", "/etc/vif": "etc_vif", ".hidden": "hidden", "-s": "s",
		"日本語": "scenario", strings.Repeat("x", 300): strings.Repeat("x", 48),
		EmbeddedLabel: "fighter", "td-" + sc.Short(): "td",
	} {
		sc.Name = name
		at, err := SaveDownload(dir, sc)
		if err != nil || filepath.Dir(at) != dir || !safe.MatchString(filepath.Base(at)) ||
			filepath.Base(at) != want+"-"+sc.Short() {
			t.Errorf("%q saved as %q, %v; want %s-%s in %s", name, at, err, want, sc.Short(), dir)
		}
	}
}

// TestALinkedScenarioIsTheOneItsDirectoryHolds: -s reads a web link to the
// directory, with or without its slash, or to its entry, nested files and all, as
// the scenario its directory holds, by the directory's name. A site that answers no
// HTTP is named with no more than a line of what it sent.
func TestALinkedScenarioIsTheOneItsDirectoryHolds(t *testing.T) {
	dir := writePrograms(t, map[string]string{"wisp": wisp})
	want := read(t, dir)
	srv := httptest.NewServer(http.FileServer(http.Dir(filepath.Dir(dir))))
	defer srv.Close()
	link := srv.URL + "/" + filepath.Base(dir)
	for _, link := range []string{link, link + "/", link + "/scenario.toml"} {
		got, err := LoadScenario(Options{Scenario: link})
		if err != nil || got.Digest() != want.Digest() || got.Name != want.Name {
			t.Errorf("%s read as %q %s, %v; want %q %s", link, got.Name, got.Short(), err, want.Name, want.Short())
		}
	}
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_, _ = io.WriteString(conn, strings.Repeat("x", 4<<10)+"\r\n\r\n")
			_ = conn.Close()
		}
	}))
	defer garbled.Close()
	if _, err := LoadScenario(Options{Scenario: garbled.URL + "/wisp"}); err == nil || len(err.Error()) > 1<<10 {
		t.Errorf("a link to a site that answers no HTTP fails as %.200q", err)
	}
}

func read(t *testing.T, dir string) Scenario {
	t.Helper()
	s, err := LoadScenario(Options{Scenario: dir})
	if err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	return s
}

// TestATransferCarriesBytesByLengthNotByScanning is why the whole container is
// deflated as one stream, not one per file: the framing is length-prefixed, so a file
// holding the container's own magic, a NUL or an unbalanced quote is taken by its
// declared length and cannot run into its neighbor. It also bounds the inflation, and
// reads no body but the one its digest names.
func TestATransferCarriesBytesByLengthNotByScanning(t *testing.T) {
	adversarial := scenarioRegion +
		"\n# VIFSCEN\x00\x00\x01 unbalanced \" and a lone ' in a comment\n" +
		"[states.MainOther]\nparent = \"Root\"\n"
	src := read(t, writeScenario(t, filepath.Join(t.TempDir(), "scenario", "fighter"), scenarioRegion))
	// TOML refuses a NUL, so it cannot load from disk; a peer's body can still carry one.
	src.files[slices.IndexFunc(src.files, func(f scenarioFile) bool { return f.name == "main.toml" })].data = []byte(adversarial)
	src.digest = digestOf(src.Marshal())

	body, err := src.MarshalCompressed()
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	back, err := UnmarshalScenarioCompressed(src.Name, src.Digest(), body)
	if err != nil {
		t.Fatalf("inflate: %v", err)
	}
	if back.Digest() != src.Digest() {
		t.Fatalf("round trip changed the digest")
	}
	region, err := fs.ReadFile(back.FS(), "main.toml")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(region) != adversarial {
		t.Errorf("region came back as %q", region)
	}
	entry, err := fs.ReadFile(back.FS(), "scenario.toml")
	if err != nil {
		t.Fatalf("read entry: %v", err)
	}
	if strings.Contains(string(entry), "MainOther") {
		t.Error("one file's bytes reached the next")
	}

	deflated := func(plain []byte) []byte {
		var out bytes.Buffer
		w, _ := flate.NewWriter(&out, flate.BestCompression)
		_, _ = w.Write(plain)
		_ = w.Close()
		return out.Bytes()
	}
	bomb := deflated(make([]byte, parameter.ScenarioMaxBytes*4))
	if _, err := UnmarshalScenarioCompressed("bomb", src.Digest(), bomb); err == nil {
		t.Fatalf("a %d-byte body inflating to %d was accepted", len(bomb), parameter.ScenarioMaxBytes*4)
	}
	// Told by its digest before anything reads it: this one is no scenario at all.
	if _, err := UnmarshalScenarioCompressed("other", src.Digest(), deflated([]byte("no scenario"))); err == nil || !strings.Contains(err.Error(), "arrived as") {
		t.Fatalf("a body of another digest than the one asked for: %v; want it refused as another", err)
	}
}

// TestAMapPlacesCursorsUnlessItSaysNot: [map] cursors = false takes the cursors off
// the map, "fixed" stands them unmoved, true or no key leaves them free on it, and
// anything else is refused, as is a step for cursors that stand unmoved.
func TestAMapPlacesCursorsUnlessItSaysNot(t *testing.T) {
	for _, c := range []struct {
		table         string
		offMap, fixed bool
		refused       bool
	}{
		{"", false, false, false},
		{"[map]\ncursors = true\n", false, false, false},
		{"[map]\ncursors = false\n", true, false, false},
		{"[map]\ncursors = \"fixed\"\n", false, true, false},
		{"[map]\ncursors = 0\n", false, false, true},
		{"[map]\ncursors = \"free\"\n", false, false, true},
		{"[map]\ncursors = \"fixed\"\nstep = \"5x3\"\n", false, true, true},
		{"[map]\nstep = \"5x0\"\n", false, false, true},
	} {
		entry := "[regions.main]\nfile = \"main.toml\"\n" + c.table
		fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
		s, err := ReadScenario("cursors", fsys, "scenario.toml")
		if c.refused {
			if err == nil {
				t.Errorf("%q was taken", c.table)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", c.table, err)
		}
		if s.CursorsOffMap != c.offMap || s.CursorsFixed != c.fixed {
			t.Errorf("%q: cursors off the map %t and fixed %t, want %t and %t", c.table, s.CursorsOffMap, s.CursorsFixed, c.offMap, c.fixed)
		}
	}
}

// TestAScenarioDeclaresItsPlayerRange: min_players and max_players default to one
// and a full roster, min may be 0, and a range nobody could join or that is upside
// down or past the roster is refused.
func TestAScenarioDeclaresItsPlayerRange(t *testing.T) {
	for _, c := range []struct {
		preamble string
		min, max int
		refused  bool
	}{
		{"", 1, parameter.MaxPlayers, false},
		{"min_players = 0\nmax_players = 2\n", 0, 2, false},
		{"min_players = 3\n", 3, parameter.MaxPlayers, false},
		{"max_players = 0\n", 0, 0, true},
		{"min_players = 3\nmax_players = 2\n", 0, 0, true},
		{fmt.Sprintf("max_players = %d\n", parameter.MaxPlayers+1), 0, 0, true},
		{"min_players = \"1\"\n", 0, 0, true},
	} {
		entry := c.preamble + "[regions.main]\nfile = \"main.toml\"\n"
		fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
		s, err := ReadScenario("players", fsys, "scenario.toml")
		switch {
		case c.refused && err == nil:
			t.Errorf("%q was taken", c.preamble)
		case !c.refused && err != nil:
			t.Errorf("%q: %v", c.preamble, err)
		case !c.refused && (s.MinPlayers != c.min || s.MaxPlayers != c.max):
			t.Errorf("%q: players %d..%d, want %d..%d", c.preamble, s.MinPlayers, s.MaxPlayers, c.min, c.max)
		}
	}
}

// TestNavigationTakesTickCounts: [navigation] field_refresh_ticks and
// route_rebuild_ticks take a tick count from one to a minute's, unset reads zero,
// and anything else, or another key, is refused.
func TestNavigationTakesTickCounts(t *testing.T) {
	for _, c := range []struct {
		table            string
		refresh, rebuild int
		refused          bool
	}{
		{"", 0, 0, false},
		{"[navigation]\nfield_refresh_ticks = 4\nroute_rebuild_ticks = 40\n", 4, 40, false},
		{"[navigation]\nfield_refresh_ticks = 0\n", 0, 0, true},
		{fmt.Sprintf("[navigation]\nroute_rebuild_ticks = %d\n", parameter.NavTicksMax+1), 0, 0, true},
		{"[navigation]\nfield_refresh_ticks = 2.5\n", 0, 0, true},
		{"[navigation]\nfield_refresh = 4\n", 0, 0, true},
	} {
		entry := "[regions.main]\nfile = \"main.toml\"\n" + c.table
		fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
		s, err := ReadScenario("navigation", fsys, "scenario.toml")
		switch {
		case c.refused && err == nil:
			t.Errorf("%q was taken", c.table)
		case !c.refused && err != nil:
			t.Errorf("%q: %v", c.table, err)
		case !c.refused && (s.NavRefreshTicks != c.refresh || s.NavRebuildTicks != c.rebuild):
			t.Errorf("%q: refresh %d, rebuild %d, want %d and %d", c.table, s.NavRefreshTicks, s.NavRebuildTicks, c.refresh, c.rebuild)
		}
	}
}

// TestAScenarioKeymapBindsPlayKeysAlone: [keymap] takes the normal, operator and
// prefix_g sections and normal_keys, each key a play action or none. A system
// action, a special key the default keymap gives one, either of which could take
// the quit or the menu from a player who joined, and any other section are refused.
func TestAScenarioKeymapBindsPlayKeysAlone(t *testing.T) {
	appends, _ := input.ActionEntry("mode_append")
	redo, _ := input.ActionEntry("redo_change")
	keys, _ := terminal.KeyByName("ctrl_r")
	for _, c := range []struct {
		table   string
		refused bool
	}{
		{"[keymap.normal]\na = \"mode_append\"\np = \"none\"\n[keymap.normal_keys]\nctrl_r = \"redo_change\"\n", false},
		{"[keymap.normal]\nj = \"quit\"\n", true},
		{"[keymap.normal_keys]\nctrl_r = \"help\"\n", true},
		{"[keymap.normal_keys]\nescape = \"redo_change\"\n", true},
		{"[keymap.overlay]\nq = \"overlay_activate\"\n", true},
		{"[keymap.normal]\na = \"no_such_action\"\n", true},
		{"keymap = 1\n", true},
	} {
		entry := c.table + "[regions.main]\nfile = \"main.toml\"\n"
		fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
		s, err := ReadScenario("keys", fsys, "scenario.toml")
		switch {
		case c.refused && err == nil:
			t.Errorf("%q was taken", c.table)
		case !c.refused && err != nil:
			t.Errorf("%q: %v", c.table, err)
		case !c.refused && (s.Keys.NormalRunes['a'] != appends || s.Keys.NormalRunes['p'].Behavior != input.BehaviorNone ||
			s.Keys.SpecialKeys[keys] != redo):
			t.Errorf("%q read as %+v and %+v", c.table, s.Keys.NormalRunes, s.Keys.SpecialKeys)
		}
	}
}

// TestAnEntryKeyNothingReadsIsRefused: a misspelled top-level key fails the read
// naming it, where it once loaded as absent.
func TestAnEntryKeyNothingReadsIsRefused(t *testing.T) {
	entry := "descripton = \"A typo.\"\n[regions.main]\nfile = \"main.toml\"\n"
	fsys := fstest.MapFS{"scenario.toml": {Data: []byte(entry)}, "main.toml": {Data: []byte(scenarioRegion)}}
	_, err := ReadScenario("typo", fsys, "scenario.toml")
	if err == nil || !strings.Contains(err.Error(), `entry "scenario.toml": unknown key "descripton"`) {
		t.Fatalf("error %v", err)
	}
}

// TestAScenarioCarriesItsBotsAsFilesOfItsOwn: the bot documents an entry's bots
// lists are carried and digested as a region file is and travel in the canonical
// form. A name finds the player's own bot, then the scenario's, then the embedded
// one, and no name the scenario's first, or default where it lists none.
func TestAScenarioCarriesItsBotsAsFilesOfItsOwn(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	root := t.TempDir()
	dir := writeScenario(t, filepath.Join(root, "scenario", "flight"), scenarioRegion)
	write := func(name, body string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(bots string) {
		write("scenario/flight/scenario.toml", "bots = "+bots+"\n[regions.main]\ninitial = \"MainStart\"\nfile = \"main.toml\"\n")
	}
	entry(`["bot/pilot.toml", "bot/spare.toml"]`)
	write("scenario/flight/bot/pilot.toml", "# pilot")
	write("scenario/flight/bot/spare.toml", "# spare")
	write("scenario/flight/pilot.toml", "# another pilot")

	sc, o := read(t, dir), Options{Dir: root}
	copied, err := UnmarshalScenario("flight", sc.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scenario{sc, copied} {
		if s.Files() != 4 || !slices.Equal(s.Bots(), []string{"pilot", "spare"}) {
			t.Fatalf("the scenario holds %d files and bots %v; want the entry, the region and its two bots in the entry's order", s.Files(), s.Bots())
		}
		for spec, want := range map[string]string{"": "pilot", "pilot": "pilot", "spare": "spare"} {
			if data, name, err := BotGraph(o, s, spec); err != nil || name != want || string(data) != "# "+want {
				t.Fatalf("bot %q = %q named %q, %v; want the scenario's %s", spec, data, name, err, want)
			}
		}
	}
	if data, name, err := BotGraph(o, Scenario{}, ""); err != nil || name != DefaultBot || len(data) == 0 {
		t.Fatalf("no name in a scenario that carries no bot = %q, %v; want the embedded %s", name, err, DefaultBot)
	}
	if _, _, err := BotGraph(o, Scenario{}, "spare"); err == nil {
		t.Fatal("another scenario's bot was found by its name")
	}
	write("bot/pilot.toml", "# mine")
	if data, _, err := BotGraph(o, sc, ""); err != nil || string(data) != "# mine" {
		t.Fatalf("with a bot of the player's own named as the scenario's = %q, %v; want the player's", data, err)
	}

	for fault, bots := range map[string]string{
		"a file the scenario lacks":   `["bot/none.toml"]`,
		"a name listed twice":         `["bot/pilot.toml", "pilot.toml"]`,
		"a name that is not one word": `["bot/my.pilot.toml"]`,
		"no list":                     `"bot/pilot.toml"`,
	} {
		write("scenario/flight/bot/my.pilot.toml", "# dotted")
		entry(bots)
		if _, err := LoadScenario(Options{Scenario: dir}); err == nil {
			t.Errorf("%s: the scenario loaded", fault)
		}
	}
}

// flyer is a bot of two networks, fly and kraken, each with the table given
func flyer(fly, kraken string) string {
	return "# a bot that flies\n[bot]\nlearn = true\nscore = { travel = 1 }\ninputs = [\"column\"]\n\n[network.fly]\ninputs = [\"energy\", \"heat\"]\n" + fly +
		"\n[network.kraken]\ninputs = [\"row\"]\noutputs = [\"move\"]\n" + kraken +
		"\n[regions.play]\ninitial = \"A\"\n\n[states.A]\non_update = [{ action = \"Steer\", payload = { network = \"fly\" } }]\n"
}

// botFixture is a root holding the scenario flight, which carries the bots pilot
// and spare, an empty user root, and what the verbs of a run of flight are given
func botFixture(t *testing.T) (o Options, sc Scenario, user string, verb func(words ...string) (string, error)) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	root := t.TempDir()
	dir := writeScenario(t, filepath.Join(root, "scenario", "flight"), scenarioRegion)
	for name, body := range map[string]string{
		"scenario.toml":  "bots = [\"bot/pilot.toml\", \"bot/spare.toml\"]\n[regions.main]\ninitial = \"MainStart\"\nfile = \"main.toml\"\n",
		"bot/pilot.toml": flyer("x = { column = -0.5, energy = 0.25 } # by hand", "[network.kraken.y]\nrow = -1.0\n"),
		"bot/spare.toml": flyer("y = { heat = 0.75 }", ""),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o, sc = Options{Dir: root}, read(t, dir)
	return o, sc, paths.PopulationDir(), func(words ...string) (string, error) {
		lines, err := BotFiles(o, sc, words)
		return strings.Join(lines, "\n"), err
	}
}

// weights reads the genomes the bot document at path writes, a network a name
func weights(t *testing.T, path string) bot.Weights {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := bot.ParseGraph("read", data)
	if err != nil {
		t.Fatal(err)
	}
	return g.Weights()
}

// TestABotIsCreatedFromItsScenariosAndTakesWeightsByNetwork: create writes a graph
// of the player's, the scenario's own with no weight or the one addressed, whole
// or with the weights of the networks its address names, one or several, and
// import gives one that exists those. A graph is addressed as a seat names one,
// by a scenario's name for its own, or with the scenario it is read in after @.
func TestABotIsCreatedFromItsScenariosAndTakesWeightsByNetwork(t *testing.T) {
	o, sc, user, verb := botFixture(t)
	pilot, _ := sc.Bot("pilot")
	nonzero := func(genes []float64) bool { return slices.ContainsFunc(genes, func(w float64) bool { return w != 0 }) }
	at := func(name string) string { return filepath.Join(user, name+".toml") }

	if _, err := verb("create", "mine"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(at("mine")); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o644 {
		t.Fatalf("a bot created is made %v; want 0644", st.Mode())
	}
	if w := weights(t, at("mine")); len(w) != 2 || nonzero(w["fly"]) || nonzero(w["kraken"]) {
		t.Fatalf("a bot created alone writes %v; want its scenario's own two networks with no weight", w)
	}
	if _, err := verb("create", "whole", "import", "pilot"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(at("whole")); !bytes.Equal(got, pilot) {
		t.Fatalf("a bot created from a source is not its document:\n%s", got)
	}
	if _, err := verb("create", "part", "import", "pilot.kraken"); err != nil {
		t.Fatal(err)
	}
	want := weights(t, at("whole"))
	if w := weights(t, at("part")); nonzero(w["fly"]) || !slices.Equal(w["kraken"], want["kraken"]) {
		t.Fatalf("a bot created with kraken's weights alone writes %v", w)
	}
	if _, err := verb("create", "both", "import", "pilot.kraken,fly"); err != nil {
		t.Fatal(err)
	}
	if w := weights(t, at("both")); !slices.Equal(w["fly"], want["fly"]) || !slices.Equal(w["kraken"], want["kraken"]) {
		t.Fatalf("a bot created with two networks named writes %v; want both", w)
	}
	for _, name := range []string{"mine", "list", "2", "a.b", "../out"} {
		if told, err := verb("create", name); err == nil {
			t.Errorf("create %s was taken: %s", name, told)
		}
	}

	// A file that is no population a run reads is not said to play on
	if err := os.WriteFile(filepath.Join(user, "mine.flight.fly.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	told, err := verb("import", "pilot.fly", "mine")
	if w := weights(t, at("mine")); err != nil || !slices.Equal(w["fly"], want["fly"]) || nonzero(w["kraken"]) || strings.Contains(told, "mine.flight.fly") {
		t.Fatalf("import of fly's weights wrote %v and told %q, %v; want fly's alone and no word of a file no run reads", w, told, err)
	}
	for _, name := range []string{"none", "../bot/mine"} {
		if told, err := verb("import", "pilot", name); err == nil {
			t.Errorf("import wrote into %s, no bot of the player's by name: %s", name, told)
		}
	}
	for _, words := range [][]string{{"import", "pilot.raid", "mine"}, {"import", "pilot.fly,fly", "mine"}, {"import", "pilot", "mine", "fly"},
		{"create", "more", "import", "pilot", "fly"}, {"create", "more", "import", "pilot@nowhere"}} {
		if told, err := verb(words...); err == nil {
			t.Errorf("%v was taken: a network its graph lacks or names twice, a word too many or a scenario not found: %s", words, told)
		}
	}

	// From a run of another scenario, flight's own bot is found by flight's name,
	// and one it carries by the scenario after @
	for source, whole := range map[string]bool{"flight": true, "flight.kraken": false, "pilot@flight": true, "pilot@flight.kraken": false} {
		name := "far" + strings.NewReplacer(".", "", "@", "").Replace(source)
		lines, err := BotFiles(o, Scenario{}, []string{"create", name, "import", source})
		if err != nil {
			t.Fatalf("%s: %v, %v", source, lines, err)
		}
		if w := weights(t, at(name)); !slices.Equal(w["kraken"], want["kraken"]) || nonzero(w["fly"]) != whole {
			t.Errorf("a graph created from %s writes %v; want that scenario's own, whole or its kraken alone", source, w)
		}
	}
}

// held is a place populations are kept that is no directory, as a browser's page
type held map[string]*paths.PrivateFile

func (h held) Names() []string            { return slices.Sorted(maps.Keys(h)) }
func (h held) Open(name string) bot.Store { return h[name] }
func (h held) Remove(name string) error   { delete(h, name); return nil }

// TestWhatBotsLearnedIsListedAndClearedByAddress: list names every graph a seat
// can play, a player's first, in the run's scenario or the one named. clear
// removes what the graph addressed learned there, or in the scenario after its @,
// one network's, several or all, and no other, wherever the run keeps it. export
// writes a graph no population proves as its document, a refusal naming the file.
func TestWhatBotsLearnedIsListedAndClearedByAddress(t *testing.T) {
	o, sc, user, verb := botFixture(t)
	if _, err := verb("create", "mine"); err != nil {
		t.Fatal(err)
	}
	told, err := verb("list")
	names := regexp.MustCompile(`(?m)^(\S+) \(([^)]+)\)`).FindAllStringSubmatch(told, -1)
	if err != nil || len(names) != 4 || names[0][1] != "mine" || names[0][2] != "yours" || names[1][1] != "pilot" || names[3][2] != "shipped" {
		t.Fatalf("list tells %q, %v; want mine, the scenario's two and the shipped one", told, err)
	}

	if far, err := BotFiles(o, Scenario{}, []string{"list", "flight"}); err != nil || !strings.HasPrefix(strings.Join(far, "\n"), told) {
		t.Fatalf("list flight from a run of another scenario tells %q, %v; want what a run of flight lists", far, err)
	}

	kept := []string{"mine.flight.fly", "mine.flight.kraken", "mine.flight.spare", "mine.other.fly", "mine.other.kraken", "mine2.flight.fly"}
	for _, stem := range kept {
		if err := os.WriteFile(filepath.Join(user, stem+".json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range [][2]string{{"mine.fly", "Cleared mine.flight.fly;"}, {"mine", "Cleared mine.flight.kraken, mine.flight.spare;"},
		{"mine@other.fly,kraken", "Cleared mine.other.fly, mine.other.kraken;"}} {
		if told, err := verb("clear", tt[0]); err != nil || !strings.HasPrefix(told, tt[1]) {
			t.Fatalf("clear %s told %q, %v; want %q", tt[0], told, err, tt[1])
		}
	}
	if left, _ := filepath.Glob(filepath.Join(user, "*.json")); len(left) != 1 {
		t.Fatalf("clear left %v; want another graph's alone", left)
	}
	if told, err := verb("clear", "mine"); err == nil {
		t.Errorf("clear of nothing kept told %q", told)
	}
	page := held{"mine.flight.fly": {}, "mine2.flight.fly": {}}
	o.Populations = page
	if told, err := BotFiles(o, sc, []string{"clear", "mine"}); err != nil || len(page) != 1 || page["mine2.flight.fly"] == nil {
		t.Fatalf("clear on a host that keeps no file told %v, %v and left %v; want mine's cleared where that host keeps it", told, err, page.Names())
	}

	file := filepath.Join(t.TempDir(), "out", "pilot.toml")
	pilot, _ := sc.Bot("pilot")
	for _, address := range []string{"pilot", "pilot.kraken"} {
		if _, err := verb("export", address, file); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(file); !bytes.Equal(got, pilot) {
			t.Fatalf("%s, which nothing proved, was exported as:\n%s", address, got)
		}
	}
	if told, err := verb("export", "pilot.raid", file); err == nil {
		t.Errorf("export took a network the graph lacks: %s", told)
	}
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := verb("export", "pilot", file); err == nil || err.Error() != "Bot file "+file+": the file is read-only" {
		t.Errorf("export over a read-only file: %v", err)
	}
}

// TestContentFilesAreScenarioFilesAndItsCorpus: the corpus files an entry's [content]
// names are carried and digested as a region file is, serve as the run's corpus in
// place of the roots', and travel in the canonical form; a name the scenario has no
// file for fails the load
func TestContentFilesAreScenarioFilesAndItsCorpus(t *testing.T) {
	dir := writeScenario(t, filepath.Join(t.TempDir(), "scenario", "tutorial"), scenarioRegion)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("scenario.toml", "[content]\nfiles = [\"lessons.toml\"]\nblocks = true\n[regions.main]\ninitial = \"MainStart\"\nfile = \"main.toml\"\n")
	write("lessons.toml", "schema = 1\n[[blocks]]\nid = \"one\"\nlines = [\"press w to jump a word\", \"press b to jump back\"]\n")

	sc := read(t, dir)
	if sc.Files() != 3 || !sc.ContentBlocks {
		t.Fatalf("scenario holds %d files, blocks %v; want the entry, the region and the corpus, laid in blocks", sc.Files(), sc.ContentBlocks)
	}
	copied, err := UnmarshalScenario("tutorial", sc.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scenario{sc, copied} {
		fsys, ok := s.Content()
		if !ok {
			t.Fatal("the scenario carries no corpus")
		}
		corpus, err := content.Load(fsys, content.DefaultPolicy())
		if err != nil || corpus.BlockCount() != 1 || corpus.LineCount() != 2 {
			t.Fatalf("the carried corpus loads as %+v, %v; want its one block of two lines", corpus, err)
		}
	}
	src, err := Corpus(Options{Scenario: dir, Content: dir}, sc)
	if err != nil || src.FS == nil || !src.Explicit || src.Label != "scenario tutorial" {
		t.Fatalf("the run's corpus = %+v, %v; want the scenario's own over the -f root", src, err)
	}

	write("scenario.toml", "[content]\nfiles = [\"missing.toml\"]\n[regions.main]\ninitial = \"MainStart\"\nfile = \"main.toml\"\n")
	if _, err := LoadScenario(Options{Scenario: dir}); err == nil {
		t.Fatal("a content file the scenario lacks loaded")
	}
}

// TestALocalTriggerSeatsOnePlayer: a transition a local event triggers is taken only
// where its player's instance holds the machine, so validation refuses a scenario
// seating more than one player that has one, naming it, and takes it at one.
func TestALocalTriggerSeatsOnePlayer(t *testing.T) {
	for players, want := range map[int]string{
		1: "",
		2: "a local event moves its machine (Main on EventModeChanged), which a run of one player alone takes: max_players is 2, want 1",
	} {
		dir := t.TempDir()
		doc := fmt.Sprintf("max_players = %d\n[regions.main]\ninitial = \"Main\"\n"+
			"[states.Main]\nparent = \"Root\"\ntransitions = [{ trigger = \"EventModeChanged\", target = \"Done\" }]\n"+
			"[states.Done]\nparent = \"Root\"\n", players)
		if err := os.WriteFile(filepath.Join(dir, "scenario.toml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ValidateScenario(Options{Scenario: dir})
		if got := fmt.Sprint(err); want == "" && err != nil || want != "" && !strings.Contains(got, want) {
			t.Errorf("max_players %d: error %v, want %q", players, err, want)
		}
	}
}
