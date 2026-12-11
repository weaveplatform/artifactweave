package sqlite

import (
	"errors"
	"fmt"
	"os"
)

// ErrServerOwned indicates that a running server owns the configured database file.
var ErrServerOwned = errors.New("another artifactweave server owns this SQLite database. Stop that server or configure a different database.dsn")

// LockServerFile claims the database file itself, so hard links and symbolic links
// contend for the same lock. The caller releases it after all server work ends.
func LockServerFile(path string) (func() error, error) {
	if path == "" {
		return nil, ErrPathRequired
	}
	// Match SQLite's creation mode, subject to the process umask.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644) //nolint:gosec // operator-configured database path and SQLite mode
	if err != nil {
		return nil, fmt.Errorf("sqlite: open ownership file: %w", err)
	}
	if err := lockServerFile(f); err != nil {
		return nil, fmt.Errorf("sqlite: lock %q: %w", path, errors.Join(err, f.Close()))
	}
	return func() error {
		if err := releaseServerFile(f); err != nil {
			return fmt.Errorf("sqlite: release %q: %w", path, err)
		}
		return nil
	}, nil
}
