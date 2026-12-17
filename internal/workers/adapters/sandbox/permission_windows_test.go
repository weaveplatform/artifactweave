package sandbox_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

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
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &token); err != nil {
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
	} {
		buf := windowsTokenInfo(t, token, field.class, field.name)
		if got := binary.LittleEndian.Uint32(buf); got != field.want {
			t.Errorf("%s = %d, want %d", field.name, got, field.want)
		}
	}
	// GetTokenInformation does not expose TokenIsLessPrivilegedAppContainer
	// on all supported Windows builds. Exercise the defining opt-out against
	// the running worker's token, with its own package as a positive control.
	const tokenAppContainerSID = 31
	buf := windowsTokenInfo(t, token, tokenAppContainerSID, "TokenAppContainerSid")
	if uintptr(len(buf)) < unsafe.Sizeof(uintptr(0)) {
		t.Fatal("truncated TOKEN_APPCONTAINER_INFORMATION")
	}
	sid := *(**windows.SID)(unsafe.Pointer(&buf[0]))
	if sid == nil || !sid.IsValid() {
		t.Fatal("invalid AppContainer SID")
	}
	packageSID := sid.String()
	runtime.KeepAlive(buf)

	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var client windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY, nil, windows.SecurityIdentification, windows.TokenImpersonation, &client); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	for _, fixture := range []struct {
		name, packageSID string
		want             bool
	}{
		{"worker package", packageSID, true},
		{"ALL APPLICATION PACKAGES", "S-1-15-2-1", false},
	} {
		descriptor := "O:SYG:SYD:(A;;FR;;;" + user.User.Sid.String() + ")(A;;FR;;;" + fixture.packageSID + ")"
		if got := windowsTokenCanRead(t, client, descriptor); got != fixture.want {
			t.Errorf("worker read access through %s = %t, want %t", fixture.name, got, fixture.want)
		}
	}
}

func windowsTokenInfo(t *testing.T, token windows.Token, class uint32, name string) []byte {
	t.Helper()
	var size uint32
	if err := windows.GetTokenInformation(token, class, nil, 0, &size); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || size < 4 {
		t.Fatalf("size of %s: %d, %v", name, size, err)
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, class, &buf[0], size, &size); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return buf
}

func windowsTokenCanRead(t *testing.T, token windows.Token, descriptor string) bool {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	// GENERIC_MAPPING and PRIVILEGE_SET from winnt.h. FILE_READ_DATA is
	// object-specific and requires no privilege to override its DACL.
	mapping := [4]uint32{windows.FILE_GENERIC_READ, windows.FILE_GENERIC_WRITE, windows.FILE_GENERIC_EXECUTE, 0x1f01ff}
	var privileges struct {
		count, control uint32
		used           [1]windows.LUIDAndAttributes
	}
	size := uint32(unsafe.Sizeof(privileges))
	var granted, accessStatus uint32
	check := windows.NewLazySystemDLL("advapi32.dll").NewProc("AccessCheck")
	completed, _, callErr := check.Call(uintptr(unsafe.Pointer(sd)), uintptr(token), windows.FILE_READ_DATA, uintptr(unsafe.Pointer(&mapping)),
		uintptr(unsafe.Pointer(&privileges)), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&granted)), uintptr(unsafe.Pointer(&accessStatus)))
	if completed == 0 {
		t.Fatalf("evaluate worker token DACL: %v", callErr)
	}
	if (accessStatus != 0) != (granted&windows.FILE_READ_DATA != 0) {
		t.Fatalf("AccessCheck returned inconsistent access status %d and granted rights %#x", accessStatus, granted)
	}
	return accessStatus != 0
}
