package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	userenv             = windows.NewLazySystemDLL("userenv.dll")
	createWorkerProfile = userenv.NewProc("CreateAppContainerProfile")
	deleteWorkerProfile = userenv.NewProc("DeleteAppContainerProfile")
)

// Starts run under Pool.mu. Close owns this state after every helper has
// exited, including when a start failed part way through provisioning.
type poolConfinement struct {
	profile     string
	sid         *windows.SID
	executable  string
	coverageDir string
}

func (*poolConfinement) tempRoot() (string, error) {
	return privatePoolRoot()
}

func (p *poolConfinement) startConfined(exe string, args []string, attr *os.ProcAttr, coverage string) (*os.Process, error) {
	if p.profile == "" {
		if err := p.createProfile("ArtifactWeave.Worker." + rand.Text()); err != nil {
			return nil, err
		}
	}
	if p.sid == nil || !p.sid.IsValid() {
		return nil, fmt.Errorf("worker-host AppContainer profile returned an invalid SID: %w", windows.ERROR_INVALID_SID)
	}
	if p.executable == "" {
		if err := p.prepareStorage(exe, attr.Dir, coverage); err != nil {
			return nil, err
		}
	}
	if p.coverageDir != "" {
		env := slices.Clone(attr.Env)
		for i, entry := range env {
			key, _, _ := strings.Cut(entry, "=")
			if strings.EqualFold(key, "GOCOVERDIR") {
				env[i] = "GOCOVERDIR=" + p.coverageDir
			}
		}
		child := *attr
		child.Env = env
		attr = &child
	}
	return runAppContainer(p.executable, args, attr, p.sid)
}

func (p *poolConfinement) createProfile(name string) error {
	// Look up both lifecycle functions before creating any persistent OS state.
	if err := createWorkerProfile.Find(); err != nil {
		return fmt.Errorf("locate CreateAppContainerProfile: %w", err)
	}
	if err := deleteWorkerProfile.Find(); err != nil {
		return fmt.Errorf("locate DeleteAppContainerProfile: %w", err)
	}
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return fmt.Errorf("encode worker-host AppContainer name: %w", err)
	}
	var sid *windows.SID
	hr, _, _ := createWorkerProfile.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if err := hresult(hr); err != nil {
		return fmt.Errorf("create private AppContainer profile for the worker-host service identity: %w", err)
	}
	p.profile, p.sid = name, sid
	return nil
}

func hresult(result uintptr) error {
	code := result & 0xffffffff // HRESULT occupies the low 32 bits of the native return register.
	if code == 0 {
		return nil
	}
	if code&0xffff0000 == 0x80070000 {
		return fmt.Errorf("AppContainer HRESULT %#08x: %w", code, syscall.Errno(code&0xffff))
	}
	return fmt.Errorf("AppContainer HRESULT %#08x: %w", code, syscall.Errno(code))
}

func (p *poolConfinement) prepareStorage(exe, work, coverage string) error {
	private, err := poolDACL()
	if err != nil {
		return err
	}
	sid := p.sid.String()
	root := filepath.Dir(work)
	if err := setPoolAccess(root, private+"(A;;FX;;;"+sid+")", false); err != nil {
		return fmt.Errorf("grant AppContainer traversal of the private worker-host root: %w", err)
	}
	writable := writablePoolACL(private, sid)
	if err := setPoolAccess(work, writable, true); err != nil {
		return fmt.Errorf("grant AppContainer access to worker-host scratch: %w", err)
	}
	if coverage != "" && p.coverageDir == "" {
		dir := filepath.Join(coverage, "artifactweave-"+rand.Text())
		if err := createPrivateDir(dir, writable); err != nil {
			return fmt.Errorf("create private Windows worker coverage directory: %w", err)
		}
		p.coverageDir = dir
	}
	p.executable, err = stageHelper(exe, root, private, sid)
	if err != nil {
		return fmt.Errorf("stage read-only AppContainer worker-host executable: %w", err)
	}
	return nil
}

func (p *poolConfinement) close() error {
	var coverageErr error
	if p.coverageDir != "" {
		coverageErr = errors.Join(collectWindowsCoverage(p.coverageDir), os.RemoveAll(p.coverageDir))
	}
	if p.sid != nil {
		_ = windows.FreeSid(p.sid)
		p.sid = nil
	}
	if p.profile == "" {
		return coverageErr
	}
	n, err := windows.UTF16PtrFromString(p.profile)
	if err != nil {
		return errors.Join(coverageErr, err)
	}
	hr, _, _ := deleteWorkerProfile.Call(uintptr(unsafe.Pointer(n)))
	if err := hresult(hr); err != nil {
		return errors.Join(coverageErr, fmt.Errorf("remove private worker-host AppContainer profile %s: %w", p.profile, err))
	}
	p.profile = ""
	return coverageErr
}
