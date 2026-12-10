package sandbox_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

func networkPermissionDenied(err error) bool {
	return errors.Is(err, windows.WSAEACCES) || errors.Is(err, fs.ErrPermission)
}

func checkNativeConfinementFailure(t *testing.T) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := relaxed()
	opts.Env = []string{"GOCOVERDIR=" + file}
	pool, events := newPool(t, opts, "fake")
	limitFailed(t, run(t, pool, compile(t, `export default () => 1`), "windows-policy", ""), sandbox.CodeKilled)
	if err := pool.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "create private Windows worker coverage directory") {
		t.Errorf("readiness after Windows refuses the policy directory: %v", err)
	}
	if seen := events.all(); len(seen) != 0 {
		t.Errorf("helper started or received frames after Windows refused the policy: %+v", seen)
	}
}

func TestUnitWindowsWorkerToken(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	pool, events := newPool(t, opts, "1")
	// Keep the helper alive after its result while the parent inspects its token.
	pool.SetActive(true)
	program := compile(t, "export default () => 42")
	succeeded(t, run(t, pool, program, "check-token", "", nil), "42")
	pid := events.runSent(t, "check-token").PID
	if pid < 1 || int64(pid) > math.MaxUint32 {
		t.Fatalf("invalid Worker process ID %d", pid)
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(proc) }()
	var token windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = token.Close() }()
	// TOKEN_INFORMATION_CLASS from winnt.h. For TokenCapabilities the
	// leading DWORD of TOKEN_GROUPS is the number of capability SIDs.
	for _, field := range []struct {
		class uint32
		name  string
		want  uint32
	}{
		{29, "TokenIsAppContainer", 1},
		{30, "TokenCapabilities.GroupCount", 0},
		{46, "TokenIsLessPrivilegedAppContainer", 1},
	} {
		var size uint32
		if err := windows.GetTokenInformation(token, field.class, nil, 0, &size); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || size < 4 {
			t.Fatalf("size of %s: %d, %v", field.name, size, err)
		}
		buf := make([]byte, size)
		if err := windows.GetTokenInformation(token, field.class, &buf[0], size, &size); err != nil {
			t.Fatalf("read %s: %v", field.name, err)
		}
		if got := binary.LittleEndian.Uint32(buf); got != field.want {
			t.Errorf("%s = %d, want %d", field.name, got, field.want)
		}
	}
}
