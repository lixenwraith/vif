package paths

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func openHeld(path string) (*os.File, error) { return os.Open(path) }

// tryLock takes f's lock for this process without waiting, false while another holds
// it; the system lets it go when f closes or the process ends.
func tryLock(f *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}
