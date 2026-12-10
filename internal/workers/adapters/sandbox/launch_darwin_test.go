package sandbox

import (
	"flag"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUnitHelperDarwinDescriptorPolicy(t *testing.T) {
	const marker = "ARTIFACTWEAVE_TEST_DESCRIPTOR_POLICY"
	if os.Getenv(marker) == "1" {
		// The parent deliberately passed only its owned, empty fixture as
		// descriptor 3. Check the kernel flag without reading the file.
		if err := closeOnHelperExec(); err != nil {
			t.Fatal(err)
		}
		flags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("descriptor 3 close-on-exec flags = %d, %v", flags, err)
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
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestUnitHelperDarwinDescriptorPolicy$")
	cmd.Env = []string{marker + "=1"}
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		cmd.Args = append(cmd.Args, "-test.gocoverdir="+f.Value.String())
	}
	cmd.ExtraFiles = []*os.File{file}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("descriptor policy: %v\n%s", err, b)
	}
}
