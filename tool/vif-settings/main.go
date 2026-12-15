// Command vif-settings brings each settings file it is given, a vif.toml or an
// input/keymap.toml, up to this build's in place (paths.UpgradeFile,
// input.UpgradeKeymapFile), as make install does the ones an earlier install left and a
// run its player's own: what this build does not take goes, what it ships and the
// file lacks comes with its comments, and every other line stays.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/paths"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: vif-settings <%s | %s>...\n", paths.SettingsFile, paths.KeymapConfigFile)
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	failed := false
	for _, path := range flag.Args() {
		if err := upgrade(path); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func upgrade(path string) error {
	up := paths.UpgradeFile
	switch filepath.Base(path) {
	case paths.SettingsFile:
	case paths.KeymapConfigFile:
		up = upgradeKeymap
	default:
		return fmt.Errorf("neither a %s nor a %s", paths.SettingsFile, paths.KeymapConfigFile)
	}
	if _, err := os.Stat(path); err != nil { // a file not there, or a link to none, is none to bring up to date
		return err
	}
	notes, err := up(path)
	if err != nil || len(notes) == 0 {
		if err == nil {
			fmt.Println("keep    " + path)
		}
		return err
	}
	fmt.Println("upgrade " + path)
	for _, n := range notes {
		fmt.Println("        " + n)
	}
	return nil
}

// upgradeKeymap brings the keymap at path up to this build's in place, as a run
// does its player's own, and names the changes; a special file, such as a link to
// /dev/null, every run reads as it stands
func upgradeKeymap(path string) ([]string, error) {
	if paths.Special(path) {
		return nil, nil
	}
	notes, invalid, err := input.UpgradeKeymapFile(path)
	return notes, cmp.Or(err, invalid)
}
