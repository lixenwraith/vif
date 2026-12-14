//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package paths

import (
	"errors"
	"os"
	"syscall"
)

// openHeld opens a pipe without waiting for a writer, as config does (one with none
// reads empty), then reads it blocking: a host that polls no pipe, as macOS, would
// otherwise fail a read that comes before the writer's first write
func openHeld(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// tryLock takes f's lock for this process without waiting, false while another holds
// it; the system lets it go when f closes or the process ends.
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
