//go:build linux && (amd64 || arm64)

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A trusted copy of this binary installs the policy before exec. exec discards
// the bootstrap's other Go runtime threads. Every thread the final helper
// starts inherits both restrictions and the helper keeps its original PID.
const confinementBootstrap = "--internal-worker-confinement"

func startConfined(exe string, args []string, attr *os.ProcAttr, coverage string) (*os.Process, error) {
	bootstrap, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find worker-host confinement bootstrap: %w", err)
	}
	command := slices.Concat([]string{bootstrap, confinementBootstrap, exe, attr.Dir, coverage}, args)
	proc, err := os.StartProcess(bootstrap, command, attr)
	if err != nil {
		return nil, fmt.Errorf("start Linux confinement bootstrap: %w", err)
	}
	return proc, nil
}

// The pool also runs test executables. Enter before dispatching either the
// registry's command tree or the test binary's TestMain.
func init() {
	if len(os.Args) < 5 || os.Args[1] != confinementBootstrap {
		return
	}
	runtime.LockOSThread()
	exe := os.Args[2]
	err := confineLinux(exe, os.Args[3], os.Args[4])
	if err == nil {
		err = closeOnHelperExec()
	}
	if err == nil {
		err = unix.Exec(exe, append([]string{exe}, os.Args[5:]...), os.Environ())
		err = fmt.Errorf("execute worker-host under its Landlock file policy (check the executable mount): %w", err)
	}
	_, _ = fmt.Fprintf(os.Stderr, "worker-host confinement: %v\n", err)
	os.Exit(1)
}

func closeOnHelperExec() error {
	// All bootstrap threads must share the Go runtime's epoll descriptors
	// until exec. Mark the shared table so the helper inherits just its pipes,
	// including when a supervisor passed a descriptor without CLOEXEC.
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return fmt.Errorf("close inherited worker-host descriptors on exec: %w", err)
	}
	return nil
}

func confineLinux(exe, dir, coverage string) error {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return fmt.Errorf("query worker-host Landlock ABI (enable Landlock in the host kernel): %w", errno)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set worker-host no_new_privs: %w", err)
	}
	if err := restrictFiles(abi, exe, dir, coverage); err != nil {
		return err
	}
	return confineSyscalls()
}

func restrictFiles(abi uintptr, exe, dir, coverage string) error {
	// The first ABI handles all bits through MAKE_SYM. Later ABIs add
	// rights at the next bits. Path truncate is always excluded by seccomp.
	handled := uint64(unix.LANDLOCK_ACCESS_FS_REFER - 1)
	if abi >= 2 {
		handled |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handled |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		handled |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	if abi >= 9 {
		handled |= unix.LANDLOCK_ACCESS_FS_RESOLVE_UNIX
	}
	rules, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&handled)), unsafe.Sizeof(handled), 0)
	if errno != 0 {
		return fmt.Errorf("create worker-host Landlock policy: %w", errno)
	}
	defer func() { _ = unix.Close(int(rules)) }()
	const read = unix.LANDLOCK_ACCESS_FS_READ_FILE
	const execute = unix.LANDLOCK_ACCESS_FS_EXECUTE
	const list = unix.LANDLOCK_ACCESS_FS_READ_DIR
	if err := allowPath(rules, exe, read|execute); err != nil {
		return err
	}
	files := uint64(read | list | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE)
	files |= handled & unix.LANDLOCK_ACCESS_FS_TRUNCATE
	for _, path := range []string{dir, coverage} {
		if path != "" {
			if err := allowPath(rules, path, files); err != nil {
				return err
			}
		}
	}
	// A race or developer binary may use dynamic libraries. Grant only
	// images actually loaded by this trusted copy of the executable.
	if err := allowLoadedImages(rules, exe); err != nil {
		return err
	}
	for _, path := range []string{"/etc/ld.so.cache", "/etc/localtime", "/dev/urandom"} {
		if err := allowPath(rules, path, read); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, rules, 0, 0); errno != 0 {
		return fmt.Errorf("enforce worker-host Landlock policy: %w", errno)
	}
	return nil
}

func allowLoadedImages(rules uintptr, exe string) error {
	maps, err := os.Open("/proc/self/maps")
	if err != nil {
		return fmt.Errorf("list worker-host runtime images: %w", err)
	}
	defer func() { _ = maps.Close() }()
	executableMapping := strings.ReplaceAll(exe, "\n", `\012`)
	lines := bufio.NewScanner(maps)
	for lines.Scan() {
		// procfs puts the pathname last and permits spaces in it.
		prefix, path, ok := strings.Cut(lines.Text(), "/")
		fields := strings.Fields(prefix)
		if !ok || len(fields) != 5 || !strings.Contains(fields[1], "x") || "/"+path == executableMapping {
			continue
		}
		if err := allowPath(rules, "/"+path, unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_EXECUTE); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read worker-host runtime images: %w", err)
	}
	return nil
}

func allowPath(rules uintptr, path string, rights uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open worker-host policy path %s: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	rule := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(fd)} //nolint:gosec // Linux descriptors are signed C ints.
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, rules, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("allow worker-host policy path %s: %w", path, errno)
	}
	return nil
}

type helperOpen struct {
	number      uint32
	flagsOffset uint32
}

var runtimeCalls = []uint32{
	unix.SYS_READ, unix.SYS_WRITE, unix.SYS_READV, unix.SYS_WRITEV,
	unix.SYS_PREAD64, unix.SYS_PWRITE64, unix.SYS_CLOSE, unix.SYS_CLOSE_RANGE,
	unix.SYS_FSTAT, unix.SYS_STATX, unix.SYS_NEWFSTATAT,
	unix.SYS_GETDENTS64, unix.SYS_LSEEK, unix.SYS_READLINKAT,
	unix.SYS_FTRUNCATE, unix.SYS_UNLINKAT, unix.SYS_RENAMEAT2,
	unix.SYS_FACCESSAT, unix.SYS_FACCESSAT2, unix.SYS_CHDIR, unix.SYS_GETCWD,
	unix.SYS_FCNTL, unix.SYS_DUP, unix.SYS_DUP3, unix.SYS_PIPE2, unix.SYS_FSYNC,
	unix.SYS_MMAP, unix.SYS_MUNMAP, unix.SYS_MREMAP, unix.SYS_MPROTECT,
	unix.SYS_MADVISE, unix.SYS_BRK, unix.SYS_SIGALTSTACK, unix.SYS_RT_SIGACTION,
	unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGRETURN, unix.SYS_RT_SIGPENDING,
	unix.SYS_FUTEX, unix.SYS_FUTEX_WAITV, unix.SYS_SET_TID_ADDRESS, unix.SYS_SET_ROBUST_LIST,
	unix.SYS_RSEQ, unix.SYS_EXECVE, unix.SYS_WAIT4, unix.SYS_WAITID,
	unix.SYS_EXIT, unix.SYS_EXIT_GROUP, unix.SYS_GETPID, unix.SYS_GETPPID, unix.SYS_GETTID,
	unix.SYS_GETUID, unix.SYS_GETGID, unix.SYS_GETEUID, unix.SYS_GETEGID, unix.SYS_GETGROUPS,
	unix.SYS_CLOCK_GETTIME, unix.SYS_CLOCK_GETRES, unix.SYS_GETTIMEOFDAY, unix.SYS_GETRUSAGE,
	unix.SYS_NANOSLEEP, unix.SYS_CLOCK_NANOSLEEP, unix.SYS_SCHED_YIELD, unix.SYS_SCHED_GETAFFINITY,
	unix.SYS_SCHED_GETSCHEDULER, unix.SYS_SCHED_GETPARAM, unix.SYS_GETCPU,
	unix.SYS_EPOLL_CREATE1, unix.SYS_EPOLL_CTL, unix.SYS_EPOLL_PWAIT, unix.SYS_EPOLL_PWAIT2,
	unix.SYS_EVENTFD2, unix.SYS_PSELECT6, unix.SYS_PPOLL, unix.SYS_GETRANDOM,
	unix.SYS_GETRLIMIT, unix.SYS_UNAME, unix.SYS_SYSINFO,
	unix.SYS_RESTART_SYSCALL, unix.SYS_MEMBARRIER,
}

func confineSyscalls() error {
	// Filter seccomp_data.arch before interpreting the syscall number.
	// Positive matches alone pass, including on x86 where x32 has a
	// separate number space but the same audit architecture.
	const load = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	const equal = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	const ret = unix.BPF_RET | unix.BPF_K
	filter := make([]unix.SockFilter, 0, 2*(len(runtimeCalls)+len(archHelperCalls))+64)
	filter = append(filter,
		unix.SockFilter{Code: load, K: 4},
		unix.SockFilter{Code: equal, Jt: 1, K: helperAuditArch},
		unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_KILL_PROCESS},
		unix.SockFilter{Code: load},
	)
	// Native threads, signals used for preemption and resource-limit queries
	// must stay inside this helper. The first argument starts at offset 16
	// in struct seccomp_data on both release architectures (little-endian).
	for _, restricted := range []struct {
		number uint32
		op     uint16
		value  uint32
	}{
		{unix.SYS_CLONE, unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, unix.CLONE_THREAD},
		{unix.SYS_TGKILL, equal, uint32(os.Getpid())}, //nolint:gosec // Linux PIDs are positive pid_t values.
		{unix.SYS_PRLIMIT64, equal, 0},
	} {
		filter = append(filter,
			unix.SockFilter{Code: equal, K: restricted.number, Jf: 4},
			unix.SockFilter{Code: load, K: 16},
			unix.SockFilter{Code: restricted.op, K: restricted.value, Jf: 1},
			unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW},
			unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)},
		)
	}
	// In ABI 1 and 2 Landlock does not mediate truncation independently.
	// Require write access for O_TRUNC, so Landlock checks WRITE_FILE
	// on the target. The standalone truncate syscall never passes.
	for _, call := range helperOpenCalls {
		filter = append(filter,
			unix.SockFilter{Code: equal, K: call.number, Jf: 7},
			unix.SockFilter{Code: load, K: call.flagsOffset},
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: unix.O_TRUNC, Jf: 3},
			unix.SockFilter{Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: unix.O_ACCMODE},
			unix.SockFilter{Code: equal, K: unix.O_WRONLY, Jt: 1},
			unix.SockFilter{Code: equal, K: unix.O_RDWR, Jf: 1},
			unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW},
			unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)},
		)
	}
	for _, number := range slices.Concat(runtimeCalls, archHelperCalls) {
		filter = append(filter, unix.SockFilter{Code: equal, K: number, Jf: 1}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	}
	// libc falls back to clone on ENOSYS when creating a runtime thread.
	filter = append(
		filter,
		unix.SockFilter{Code: equal, K: unix.SYS_CLONE3, Jf: 1},
		unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)},
		unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)},
	)
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]} //nolint:gosec // The fixed program is under the 4096-instruction kernel limit.
	if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&program))); errno != 0 {
		return fmt.Errorf("enforce worker-host seccomp policy (permit seccomp filters on the host): %w", errno)
	}
	return nil
}
