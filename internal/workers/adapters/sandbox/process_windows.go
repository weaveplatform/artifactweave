package sandbox

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// These Win32 process creation attributes are defined in WinBase.h.
// LPAC removes implicit ALL APPLICATION PACKAGES access. With no capability
// SIDs the helper receives no network capabilities.
const (
	attributeSecurityCapabilities   = 0x00020009
	attributeChildProcessPolicy     = 0x0002000e
	attributeAllApplicationPackages = 0x0002000f
	allApplicationPackagesOptOut    = 1
)

type securityCapabilities struct {
	appContainer *windows.SID
	capabilities *windows.SIDAndAttributes
	count        uint32
	reserved     uint32
}

func runAppContainer(exe string, args []string, attr *os.ProcAttr, sid *windows.SID) (*os.Process, error) {
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, fmt.Errorf("encode staged worker-host path: %w", err)
	}
	cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe, windowsWorkerBootstrap}, args...)))
	if err != nil {
		return nil, fmt.Errorf("encode worker-host command line: %w", err)
	}
	dir, err := windows.UTF16PtrFromString(attr.Dir)
	if err != nil {
		return nil, fmt.Errorf("encode worker-host working directory: %w", err)
	}
	entries, err := appContainerEnvironment(attr.Env)
	if err != nil {
		return nil, err
	}
	env, err := windowsEnvironment(entries)
	if err != nil {
		return nil, err
	}
	if len(attr.Files) != 3 {
		return nil, fmt.Errorf("worker-host requires three IPC handles, got %d: %w", len(attr.Files), windows.ERROR_INVALID_PARAMETER)
	}
	var handles [3]windows.Handle
	for i, f := range attr.Files {
		if f == nil {
			return nil, fmt.Errorf("missing worker-host IPC handle %d: %w", i, windows.ERROR_INVALID_HANDLE)
		}
		handle := windows.Handle(f.Fd())
		kind, err := windows.GetFileType(handle)
		if err != nil {
			return nil, fmt.Errorf("inspect worker-host IPC handle %d: %w", i, err)
		}
		if kind != windows.FILE_TYPE_PIPE {
			return nil, fmt.Errorf("worker-host IPC handle %d is not a pipe: %w", i, windows.ERROR_INVALID_HANDLE)
		}
		if err := windows.DuplicateHandle(windows.CurrentProcess(), handle, windows.CurrentProcess(), &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, fmt.Errorf("duplicate worker-host IPC handle %d: %w", i, err)
		}
		defer func(h windows.Handle) { _ = windows.CloseHandle(h) }(handles[i])
	}
	defer runtime.KeepAlive(attr)
	list, err := windows.NewProcThreadAttributeList(4)
	if err != nil {
		return nil, fmt.Errorf("allocate worker-host process attributes: %w", err)
	}
	defer list.Delete()
	capabilities := securityCapabilities{appContainer: sid}
	optOut := uint32(allApplicationPackagesOptOut)
	// The pool owns and reaps a single helper. Descendants could keep its
	// pipes and private profile in use after that helper exits.
	restrictChildren := uint32(1) // PROCESS_CREATION_CHILD_PROCESS_RESTRICTED
	for _, a := range []struct {
		key  uintptr
		ptr  unsafe.Pointer
		size uintptr
	}{
		{attributeSecurityCapabilities, unsafe.Pointer(&capabilities), unsafe.Sizeof(capabilities)},
		{attributeChildProcessPolicy, unsafe.Pointer(&restrictChildren), unsafe.Sizeof(restrictChildren)},
		{attributeAllApplicationPackages, unsafe.Pointer(&optOut), unsafe.Sizeof(optOut)},
		{windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)},
	} {
		if err := list.Update(a.key, a.ptr, a.size); err != nil {
			return nil, fmt.Errorf("set worker-host process attribute %#x: %w", a.key, err)
		}
	}
	var startup windows.StartupInfoEx
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = handles[0], handles[1], handles[2]
	startup.ProcThreadAttributeList = list.List()
	var pi windows.ProcessInformation
	// CREATE_NO_WINDOW asks Windows to start an invisible console host.
	// This pipe-only helper forbids child processes and needs no console.
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.DETACHED_PROCESS)
	if err := windows.CreateProcess(app, cmd, nil, nil, true, flags, &env[0], dir, &startup.StartupInfo, &pi); err != nil {
		return nil, fmt.Errorf("create least-privilege AppContainer process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(pi.Thread) }()
	defer func() { _ = windows.CloseHandle(pi.Process) }()
	// The original handle keeps the PID associated with this exact process
	// while os.FindProcess obtains the handle used by the pool's Wait/Kill.
	proc, err := os.FindProcess(int(pi.ProcessId))
	if err == nil {
		if _, err = windows.ResumeThread(pi.Thread); err == nil {
			return proc, nil
		}
		_ = proc.Release()
	}
	if stop := windows.TerminateProcess(pi.Process, 1); stop != nil {
		return nil, fmt.Errorf("stop suspended helper after %w: %w", err, stop)
	}
	if _, wait := windows.WaitForSingleObject(pi.Process, windows.INFINITE); wait != nil {
		return nil, fmt.Errorf("reap suspended helper after %w: %w", err, wait)
	}
	return nil, fmt.Errorf("attach to suspended worker-host: %w", err)
}

const windowsWorkerBootstrap = "--internal-worker-lpac-environment"

var windowsProfileKeys = []string{"LOCALAPPDATA", "APPDATA", "USERPROFILE", "TEMP", "TMP"}

// CreateProcessW uses LOCALAPPDATA to locate the registered AppContainer.
// Windows redirects profile storage, TEMP and TMP into the container itself.
func appContainerEnvironment(allowed []string) ([]string, error) {
	path, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DONT_VERIFY)
	if err != nil {
		return nil, fmt.Errorf("resolve LOCALAPPDATA for AppContainer startup: %w", err)
	}
	entries := slices.DeleteFunc(slices.Clone(allowed), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(windowsProfileKeys, strings.ToUpper(name))
	})
	return append(entries, "LOCALAPPDATA="+path), nil
}

// The staged helper is already in its LPAC here. Drop creation-only paths
// before the worker-host command, test helper, or any script receives input.
func init() {
	if len(os.Args) < 2 || os.Args[1] != windowsWorkerBootstrap {
		return
	}
	os.Args = slices.Delete(os.Args, 1, 2)
	for _, key := range windowsProfileKeys {
		if _, present := os.LookupEnv(key); present {
			if err := os.Unsetenv(key); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "clear AppContainer startup variable %s: %v\n", key, err)
				os.Exit(1)
			}
		}
	}
}

// CreateProcessW expects a sorted, double-NUL-terminated Unicode block. A nil
// pointer would silently give the child the registry process's own environment.
func windowsEnvironment(entries []string) ([]uint16, error) {
	var block []uint16
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b string) int {
		return strings.Compare(strings.ToUpper(a), strings.ToUpper(b))
	})
	for _, entry := range sorted {
		encoded, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, fmt.Errorf("encode worker-host environment: %w", err)
		}
		block = append(block, encoded...)
	}
	if len(block) == 0 {
		return []uint16{0, 0}, nil
	}
	return append(block, 0), nil
}
