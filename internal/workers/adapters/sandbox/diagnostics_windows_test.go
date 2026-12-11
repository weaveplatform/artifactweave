package sandbox_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// Compare the Go and Win32 file paths before touching Winsock's process
// reference count. Each helper gets its own files within the pool scratch.
func logFixtureDiagnostics(out io.Writer, process, dir string) {
	prefix := fmt.Sprintf("%s Windows fixture pid=%d", process, os.Getpid())
	base := filepath.Join(dir, fmt.Sprintf("diagnostic-%d", os.Getpid()))
	data := []byte("inside")
	err := os.WriteFile(base+"-go", data, 0o600)
	// Preserve the failing operation and errno without logging the user's path.
	op := "os.WriteFile"
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		op += "/" + pathErr.Op
		err = pathErr.Err
	}
	_, _ = fmt.Fprintf(out, "%s %s=%s\n", prefix, op, windowsStatus(err))
	logNativeFile(out, prefix, base+"-win32", data)

	// WSAStartup returns its own status directly. GetLastError does not
	// report the result of this call.
	var wsa windows.WSAData
	err = windows.WSAStartup(0x0202, &wsa)
	_, _ = fmt.Fprintf(out, "%s WSAStartup(2.2)=%s\n", prefix, windowsStatus(err))
	if err == nil {
		_, _ = fmt.Fprintf(out, "%s WSACleanup=%s\n", prefix, windowsStatus(windows.WSACleanup()))
	}
}

func logNativeFile(out io.Writer, prefix, path string, data []byte) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		_, _ = fmt.Fprintf(out, "%s UTF16PtrFromString=%s\n", prefix, windowsStatus(err))
		return
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.CREATE_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	_, _ = fmt.Fprintf(out, "%s CreateFileW=%s\n", prefix, windowsStatus(err))
	if err != nil {
		return
	}
	defer func() {
		_, _ = fmt.Fprintf(out, "%s CloseHandle=%s\n", prefix, windowsStatus(windows.CloseHandle(h)))
	}()
	var written, read uint32
	err = windows.WriteFile(h, data, &written, nil)
	_, _ = fmt.Fprintf(out, "%s WriteFile=%s bytes=%d\n", prefix, windowsStatus(err), written)
	_, err = windows.SetFilePointer(h, 0, nil, windows.FILE_BEGIN)
	_, _ = fmt.Fprintf(out, "%s SetFilePointer=%s\n", prefix, windowsStatus(err))
	if err != nil {
		return
	}
	got := make([]byte, len(data))
	err = windows.ReadFile(h, got, &read, nil)
	_, _ = fmt.Fprintf(out, "%s ReadFile=%s bytes=%d match=%t\n", prefix, windowsStatus(err), read, bytes.Equal(got, data))
}

func windowsStatus(err error) string {
	if err == nil {
		return "0"
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return fmt.Sprintf("%d (%s)", uint32(errno), errno.Error())
	}
	return err.Error()
}
