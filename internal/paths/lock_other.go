//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd || aix || windows)

package paths

import "os"

func openHeld(path string) (*os.File, error) { return os.Open(path) }

// tryLock takes no lock on a system vif locks no file on: a place there is held from
// this process's other stores alone.
func tryLock(*os.File) (bool, error) { return true, nil }
