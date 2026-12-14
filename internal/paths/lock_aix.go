package paths

import (
	"errors"
	"io"
	"os"
	"syscall"
)

func openHeld(path string) (*os.File, error) { return os.Open(path) }

// tryLock takes f's lock for this process without waiting, false while another holds
// it: a record lock over the whole file, aix having no flock, which the system lets go
// when the process closes any descriptor of the file or ends.
func tryLock(f *os.File) (bool, error) {
	err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart})
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
		return false, nil
	}
	return err == nil, err
}
