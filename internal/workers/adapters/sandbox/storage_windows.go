package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DACLs on the pool root and its children are protected from the account's
// TEMP directory, which Windows services may share. The server and SYSTEM
// retain control for staging and cleanup.
func poolDACL() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read worker-host service identity: %w", err)
	}
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.User.Sid.String() + ")", nil
}

func createPrivateDir(path, descriptor string) error {
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open parent of worker-host directory: %w", err)
	}
	defer func() { _ = parent.Close() }()
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(windows.Handle(parent.Fd()), nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return fmt.Errorf("check worker-host scratch volume: %w", err)
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return fmt.Errorf("worker-host scratch volume requires persistent access control lists: %w", windows.ERROR_NOT_SUPPORTED)
	}
	sd, err := windows.SecurityDescriptorFromString(descriptor)
	if err != nil {
		return fmt.Errorf("parse private directory security descriptor: %w", err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode private directory path: %w", err)
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(name, &sa); err != nil {
		return fmt.Errorf("create private directory: %w", err)
	}
	return nil
}

func privatePoolRoot() (string, error) {
	dacl, err := poolDACL()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(os.TempDir(), "artifactweave-worker-host-"+rand.Text())
	if err := createPrivateDir(dir, dacl); err != nil {
		return "", fmt.Errorf("create private worker-host root: %w", err)
	}
	return dir, nil
}

// Set security only on the pool's own paths. The service's installed binary,
// ancestors of TEMP, and the coverage collector keep their existing ACLs.
func setPoolAccess(path, descriptor string, lowIntegrity bool) error {
	sd, err := windows.SecurityDescriptorFromString(descriptor)
	if err != nil {
		return fmt.Errorf("parse worker-host file security descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("read worker-host discretionary ACL: %w", err)
	}
	var label *windows.ACL
	info := windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if lowIntegrity {
		label, _, err = sd.SACL()
		if err != nil {
			return fmt.Errorf("read worker-host integrity label: %w", err)
		}
		info |= windows.LABEL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.SECURITY_INFORMATION(info), nil, nil, dacl, label); err != nil {
		return fmt.Errorf("set worker-host file permissions: %w", err)
	}
	return nil
}

func writablePoolACL(private, sid string) string {
	// Grant read/write/traverse on the directory and modify on its children.
	// Low integrity is required for writes even when the DACL grants them.
	return private + "(A;;0x1201bf;;;" + sid + ")(A;OICIIO;0x1301bf;;;" + sid + ")S:(ML;OICI;NW;;;LW)"
}

func stageHelper(exe, root, private, sid string) (string, error) {
	path := filepath.Join(root, "worker-host.exe")
	src, err := os.Open(exe)
	if err != nil {
		return "", fmt.Errorf("open worker-host executable: %w", err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("create staged worker-host executable: %w", err)
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Close()); err == nil {
		// Give the LPAC read/execute rights on the private copy only after
		// staging has finished. It cannot replace the file in its parent.
		err = setPoolAccess(path, private+"(A;;GRGX;;;"+sid+")", false)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

// Instrumented tests use a private, low-integrity directory on the same volume
// as the collector. Only completed Go coverage files are published after all
// helpers exit. No grant is needed on the collector's other files.
var goCoverageFile = regexp.MustCompile(`^(covmeta\.[0-9a-f]{32}|covcounters\.[0-9a-f]{32}\.[0-9]+\.[0-9]+)$`)

func collectWindowsCoverage(dir string) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("enumerate worker-host coverage files: %w", err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !goCoverageFile.MatchString(e.Name()) {
			continue
		}
		if err := os.Link(filepath.Join(dir, e.Name()), filepath.Join(filepath.Dir(dir), e.Name())); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("publish worker-host coverage file: %w", err)
		}
	}
	return nil
}
