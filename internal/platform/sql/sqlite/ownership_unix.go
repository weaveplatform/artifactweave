//go:build unix && !darwin

package sqlite

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockServerFile(f *os.File) error {
	// flock is independent of SQLite's POSIX byte-range locks on local Linux files.
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrServerOwned
	}
	return err //nolint:wrapcheck // LockServerFile supplies the operation and path.
}

func releaseServerFile(f *os.File) error {
	return f.Close() //nolint:wrapcheck // LockServerFile supplies the operation and path.
}
