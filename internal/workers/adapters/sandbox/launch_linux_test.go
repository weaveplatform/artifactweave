//go:build linux && (amd64 || arm64)

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// exec replaces the bootstrap before the coverage runtime can flush its
// counters. Exercise the same kernel calls on a disposable locked thread,
// which Go retires when the goroutine returns.
func TestUnitHelperLinuxPolicy(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name           string
		work, coverage string
		want           error
	}{
		{"allowed", dir, dir, nil},
		{"missing working directory", dir + "/absent", "", unix.ENOENT},
		{"invalid coverage directory", dir, exe, unix.EINVAL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan error, 1)
			go func() {
				runtime.LockOSThread()
				ch <- confineLinux(exe, tc.work, tc.coverage)
			}()
			if err := <-ch; !errors.Is(err, tc.want) {
				t.Fatalf("apply helper policy: %v, want %v", err, tc.want)
			}
		})
	}
}

// Run the policy with the first ABI's actual set of handled rights, even on
// a newer kernel. The ordinary out-of-directory truncate must still be
// rejected on an ABI that has no independent Landlock truncate permission.
func TestUnitHelperLinuxABI1Policy(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scratch, outside := t.TempDir(), t.TempDir()+"/outside"
	if err := os.WriteFile(outside, []byte("server fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			done <- err
			return
		}
		if err := restrictFiles(1, exe, scratch, ""); err != nil {
			done <- err
			return
		}
		if err := confineSyscalls(); err != nil {
			done <- err
			return
		}
		if err := os.WriteFile(scratch+"/inside", []byte("worker"), 0o600); err != nil {
			done <- err
			return
		}
		for _, operation := range []func() error{
			func() error { _, err := os.ReadFile(outside); return err },
			func() error { return os.Truncate(outside, 0) },
		} {
			if err := operation(); !errors.Is(err, os.ErrPermission) {
				done <- fmt.Errorf("ABI 1 expected a permission denial, got %v", err)
				return
			}
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "server fixture" {
		t.Fatalf("parent file = %q, %v", b, err)
	}
}

// The bootstrap's Go threads share a single runtime poller until exec.
// Check the inherited descriptor's flag on another OS thread to detect an
// accidental split of their descriptor table.
func TestUnitHelperLinuxDescriptorPolicy(t *testing.T) {
	const marker = "ARTIFACTWEAVE_TEST_LINUX_DESCRIPTOR_POLICY"
	if os.Getenv(marker) == "1" {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := closeOnHelperExec(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			flags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
			if err == nil && flags&unix.FD_CLOEXEC == 0 {
				err = errors.New("inherited descriptor remains open across exec on a sibling bootstrap thread")
			}
			done <- err
		}()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	file, err := os.CreateTemp(t.TempDir(), "empty")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestUnitHelperLinuxDescriptorPolicy$")
	cmd.Env = []string{marker + "=1"}
	cmd.ExtraFiles = []*os.File{file}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap descriptors: %v\n%s", err, b)
	}
}
