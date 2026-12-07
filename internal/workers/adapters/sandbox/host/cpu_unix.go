//go:build !windows

package host

import (
	"syscall"
	"time"
)

// processCPU returns the helper's user and system CPU time so far, all
// threads included, so the garbage collection a script causes counts
// against it.
func processCPU() time.Duration {
	var ru syscall.Rusage
	// RUSAGE_SELF with a valid pointer cannot fail: getrusage reports only
	// EFAULT and EINVAL.
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
