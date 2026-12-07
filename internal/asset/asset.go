// Package asset holds every shipped file the binary must be able to play without a
// host filesystem: the fallback scenario and typing corpus, the keymaps and default
// settings, the shipped bot graphs, the audio bank, the version a source archive
// carries, and the splash font. The directories served as fs.FS are narrowed with
// fs.Sub, so each runtime root is its category.
package asset

import (
	"embed"
	"io/fs"
	"runtime/debug"
	"strings"
)

//go:embed scenario/*.toml content/*.toml input/*.toml vif.toml bot/*.toml
var assetFS embed.FS

// A set of its own, so a build with no audio, which never asks for it, links none
//
//go:embed audio/bank/*.toml
var bankFS embed.FS

// BankSounds names the audio bank's sound documents in load order, a later one's
// entry over an earlier one's of its name; BankMusic is its patterns.
var BankSounds = []string{"sfx.toml", "drums.toml", "voices.toml"}

const BankMusic = "music.toml"

// AudioBank holds the bank the binary plays where no root holds a document of it.
func AudioBank() fs.FS { return sub(bankFS, "audio/bank") }

var (
	// FighterScenario is the fighter campaign, the scenario a run falls back to;
	// FighterScenarioEntry is its entry.
	FighterScenario fs.FS
	// DefaultContent is the fallback typing corpus.
	DefaultContent fs.FS
	// DefaultBots holds the shipped bot graphs, one <name>.toml each.
	DefaultBots fs.FS
	// Keymaps holds the shipped keymaps by name: keymap.toml, the built-in table,
	// and those read over it, as vim.toml.
	Keymaps fs.FS
)

const FighterScenarioEntry = "scenario.toml"

// DefaultKeymap is the keymap TOML the binary falls back to.
var DefaultKeymap []byte

// DefaultSettings is the vif.toml whose values stand when no root holds one.
var DefaultSettings []byte

// A missing group is a broken build artifact, not a recoverable user error.
func init() {
	FighterScenario = sub(assetFS, "scenario")
	DefaultContent = sub(assetFS, "content")
	DefaultBots = sub(assetFS, "bot")
	Keymaps = sub(assetFS, "input")
	DefaultKeymap = read("input/keymap.toml")
	DefaultSettings = read("vif.toml")
}

// versionStamp is "$Format:...$" in a checkout; git archive, GitHub's archives
// included, expands it to the tag and commit through .gitattributes export-subst.
//
//go:embed version.txt
var versionStamp string

// Version is the release and commit the binary was built from: a source archive's
// stamp first, since an unpacked archive may sit inside an unrelated repository,
// then the Go toolchain's VCS stamp, then "(devel)" and no commit.
func Version() (version, revision string) {
	if !strings.HasPrefix(versionStamp, "$Format") {
		switch fields := strings.Fields(versionStamp); len(fields) {
		case 2:
			return fields[0], fields[1]
		case 1:
			return "(devel)", fields[0]
		}
	}
	version = "(devel)"
	if bi, ok := debug.ReadBuildInfo(); ok {
		if bi.Main.Version != "" {
			version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" {
				revision = s.Value
			}
		}
	}
	return version, revision
}

// Build is how the player and a refusal name this build: the commit it was built from,
// after its release when it is one. A pseudo-version only repeats the commit.
func Build() string {
	version, revision := Version()
	if revision == "" {
		return version
	}
	short := revision[:min(len(revision), 8)]
	if version == "(devel)" || strings.Contains(version, revision[:min(len(revision), 12)]) {
		return short
	}
	return version + " (" + short + ")"
}

func read(name string) []byte {
	data, err := assetFS.ReadFile(name)
	if err != nil {
		panic("asset: embedded " + name + " missing")
	}
	return data
}

func sub(files embed.FS, dir string) fs.FS {
	f, err := fs.Sub(files, dir)
	if err != nil {
		panic("asset: embedded " + dir + " missing")
	}
	return f
}
