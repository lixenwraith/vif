//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package paths

import (
	"errors"
	"os"
	"syscall"
)

// tryLock takes f's lock for this process without waiting, false while another holds
// it; the system lets it go when f closes or the process ends.
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
