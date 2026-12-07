//go:build windows

package sandbox_test

import "golang.org/x/sys/windows"

// stillActive is GetExitCodeProcess's code for a process that has not
// exited (STILL_ACTIVE).
const stillActive = 259

// alive reports whether process pid still runs. Opening the process is not
// enough: an exited process's object, and so its pid, lives on while any
// handle to it is open, so the probe asks for its exit code instead.
func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // a pid
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
