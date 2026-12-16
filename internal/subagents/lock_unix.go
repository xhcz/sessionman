//go:build !windows

package subagents

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryDaemonLock(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// A replaced lease path might now be a FIFO. Verify its type without blocking.
func openLease(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
}
