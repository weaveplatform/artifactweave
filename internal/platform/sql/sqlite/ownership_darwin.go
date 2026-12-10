package sqlite

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockServerFile(f *os.File) error {
	// Darwin unifies flock and POSIX locking, so a whole-file lock would also
	// exclude SQLite's own connections. Use one byte beyond SQLite's maximum
	// database size. An open-file-description lock survives the pool closing
	// other descriptors for this inode.
	const fOFDSetLK = 90 // F_OFD_SETLK in Darwin's sys/fcntl.h
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 1 << 62, Len: 1}
	err := unix.FcntlFlock(f.Fd(), fOFDSetLK, &lock)
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return ErrServerOwned
	}
	return err //nolint:wrapcheck // LockServerFile supplies the operation and path.
}

func releaseServerFile(f *os.File) error {
	return f.Close() //nolint:wrapcheck // LockServerFile supplies the operation and path.
}
