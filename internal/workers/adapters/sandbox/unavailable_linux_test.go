//go:build linux && (amd64 || arm64)

package sandbox_test

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// An additional filter on this test process models a host where the kernel
// rejects the Landlock query. Its descendants inherit only that extra denial.
func TestUnitHelperRejectsUnavailableLandlock(t *testing.T) {
	testLinuxHostPolicy(t, unix.SYS_LANDLOCK_CREATE_RULESET, "enable Landlock in the host kernel")
}

func checkNativeConfinementFailure(t *testing.T) {
	testLinuxHostPolicy(t, unix.SYS_SECCOMP, "permit seccomp filters on the host")
}

func testLinuxHostPolicy(t *testing.T, blocked uint32, diagnostic string) {
	t.Helper()
	const marker = "ARTIFACTWEAVE_TEST_RESTRICTED_HOST"
	if os.Getenv(marker) != "1" {
		t.Parallel()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$")
		cmd.Env = []string{marker + "=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restricted test host: %v\n%s", err, out)
		}
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: blocked, Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EOPNOTSUPP)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	failed, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	if errno != 0 || failed != 0 {
		t.Fatalf("install test host policy: %d, %v", failed, errno)
	}
	pool, events := newPool(t, relaxed(), "1")
	if err := pool.Ready(context.Background()); err != nil {
		t.Fatalf("idle pool: %v", err)
	}
	limitFailed(t, run(t, pool, compile(t, "export default () => 1"), "unavailable", ""), sandbox.CodeKilled)
	if err := pool.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Errorf("missing kernel policy diagnostic: %v", err)
	}
	if n := len(events.find("start", "")) + len(events.find("send", "")); n != 0 {
		t.Fatalf("helper became ready or accepted a frame after kernel refused enforcement: %v", events.all())
	}
}
