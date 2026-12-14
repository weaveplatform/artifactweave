package sqlite

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// Windows range locks also exclude reads and writes, so the byte at 1<<62
// must lie beyond SQLite's locking bytes and maximum database size.
const serverLockOffsetHigh = 1 << 30

func lockServerFile(f *os.File) error {
	pos := windows.Overlapped{OffsetHigh: serverLockOffsetHigh}
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &pos)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrServerOwned
	}
	return err //nolint:wrapcheck // LockServerFile supplies the operation and path.
}

func releaseServerFile(f *os.File) error {
	// Closing a handle alone can release the lock asynchronously on Windows.
	pos := windows.Overlapped{OffsetHigh: serverLockOffsetHigh}
	err := windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &pos)
	return errors.Join(err, f.Close())
}
