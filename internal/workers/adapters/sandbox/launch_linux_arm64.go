package sandbox

import "golang.org/x/sys/unix"

const helperAuditArch = unix.AUDIT_ARCH_AARCH64

var archHelperCalls = []uint32{}

var helperOpenCalls = []helperOpen{{unix.SYS_OPENAT, 32}}
