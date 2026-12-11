package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// sandbox-exec enters the profile before replacing itself with the helper.
// Parameters keep paths (including quotes and parentheses) out of the policy.
const helperProfile = `(version 1)
(deny default)
(import "dyld-support.sb")
(allow process-exec (literal (param "HELPER")))
(allow file-read* file-map-executable (literal (param "HELPER")))
(allow file-read* file-map-executable (subpath "/System/Library") (subpath "/usr/lib"))
(allow file-read-metadata (literal "/") (literal "/dev"))
(allow file-read* (literal "/dev/null") (literal "/dev/urandom") (literal "/dev/random"))
(allow file-read* file-write* (subpath (param "WORKDIR")))
(allow sysctl-read (sysctl-name-prefix "hw.") (sysctl-name-prefix "kern.os") (sysctl-name "kern.boottime" "kern.usrstack64" "kern.argmax"))
(allow signal (target self))
(allow mach-lookup (global-name "com.apple.system.logger"))
`

func startConfined(exe string, args []string, attr *os.ProcAttr, coverage string) (*os.Process, error) {
	profile := helperProfile
	command := []string{"/usr/bin/sandbox-exec", "-D", "HELPER=" + exe, "-D", "WORKDIR=" + attr.Dir}
	// /etc/localtime is a symlink into the system's current timezone
	// database. Seatbelt matches the resolved file when goja's Date uses it.
	zone, err := filepath.EvalSymlinks("/etc/localtime")
	switch {
	case err == nil:
		profile += `(allow file-read* (literal (param "ZONE")))`
		command = append(command, "-D", "ZONE="+zone)
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("resolve worker-host timezone: %w", err)
	}
	if coverage != "" {
		profile += `(allow file-read* file-write* (subpath (param "COVERAGE")))`
		command = append(command, "-D", "COVERAGE="+coverage)
	}
	command = append(command, "-p", profile, exe)
	bootstrap, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find macOS confinement bootstrap: %w", err)
	}
	argv := append([]string{bootstrap, darwinBootstrap}, command...)
	proc, err := os.StartProcess(bootstrap, append(argv, args...), attr)
	if err != nil {
		return nil, fmt.Errorf("start macOS confinement bootstrap: %w", err)
	}
	return proc, nil
}

const darwinBootstrap = "--internal-worker-confinement"

// Go forwards ambient file descriptors without FD_CLOEXEC. In this trusted
// bootstrap the registry has already connected the three pipes. Mark the
// inherited remainder before exec so a service manager cannot accidentally
// hand its open files or sockets to sandbox-exec and the helper.
func init() {
	if len(os.Args) < 4 || os.Args[1] != darwinBootstrap || os.Args[2] != "/usr/bin/sandbox-exec" {
		return
	}
	syscall.ForkLock.Lock()
	err := closeOnHelperExec()
	if err == nil {
		err = unix.Exec("/usr/bin/sandbox-exec", os.Args[2:], os.Environ())
	}
	syscall.ForkLock.Unlock()
	_, _ = fmt.Fprintf(os.Stderr, "start macOS sandbox-exec: %v\n", err)
	os.Exit(1)
}

func closeOnHelperExec() error {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		return fmt.Errorf("enumerate inherited worker-host descriptors: %w", err)
	}
	for _, entry := range entries {
		fd, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil || fd < 3 {
			continue
		}
		// ReadDir closed its own descriptor before returning.
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
			return fmt.Errorf("set close-on-exec for worker-host descriptor: %w", err)
		}
	}
	return nil
}
