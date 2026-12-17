package sandbox

import "golang.org/x/sys/unix"

const helperAuditArch = unix.AUDIT_ARCH_X86_64

var archHelperCalls = []uint32{
	unix.SYS_STAT,
	unix.SYS_LSTAT,
	unix.SYS_READLINK,
	unix.SYS_ACCESS,
	unix.SYS_EPOLL_WAIT,
	unix.SYS_ARCH_PRCTL,
	unix.SYS_UNLINK,
	unix.SYS_RENAME,
	unix.SYS_DUP2,
	unix.SYS_POLL,
	unix.SYS_PIPE,
}

var helperOpenCalls = []helperOpen{{unix.SYS_OPENAT, 32}, {unix.SYS_OPEN, 24}}
