//go:build windows

package host

import (
	"time"

	"golang.org/x/sys/windows"
)

// processCPU returns the helper's user and kernel CPU time so far, all
// threads included, so the garbage collection a script causes counts
// against it.
func processCPU() time.Duration {
	var creation, exit, kernel, user windows.Filetime
	// The current process's pseudo-handle always has the query right, so
	// GetProcessTimes cannot fail on it.
	_ = windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user)
	return filetime(kernel) + filetime(user)
}

// filetime converts a FILETIME span, counted in 100-nanosecond units.
func filetime(f windows.Filetime) time.Duration {
	return time.Duration(int64(f.HighDateTime)<<32|int64(f.LowDateTime)) * 100
}
