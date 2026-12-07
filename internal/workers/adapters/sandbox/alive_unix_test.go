//go:build !windows

package sandbox_test

import (
	"errors"
	"syscall"
)

// alive reports whether process pid still runs. Signal 0 checks the pid
// without signalling it; ESRCH means no process has it. A reaped helper
// has no zombie entry left, so this is false once Close has waited for it.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
