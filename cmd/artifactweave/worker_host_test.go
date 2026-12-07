package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// TestMain lets the test binary stand in for the artifactweave binary: run
// with the arguments "worker-host", it executes the real command tree.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "worker-host" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestUnitWorkerHostIsHidden(t *testing.T) {
	root := newRoot()
	var help bytes.Buffer
	root.SetOut(&help)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(help.String(), "worker-host") || !strings.Contains(help.String(), "serve") {
		t.Fatalf("artifactweave --help lists worker-host or misses serve:\n%s", help.String())
	}
	cmd, _, err := root.Find([]string{"worker-host"})
	if err != nil || cmd.Name() != "worker-host" || !cmd.Hidden {
		t.Fatalf("worker-host command = %v (hidden %v), %v", cmd.Name(), cmd.Hidden, err)
	}
	root.SetArgs([]string{"worker-host", "extra"})
	if err := root.Execute(); err == nil {
		t.Fatal("worker-host accepted an argument")
	}
}

func TestUnitWorkerHostAnswersReadyWithEmptyEnvironment(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "worker-host")
	// The pool starts helpers with an emptied environment, keeping only
	// SYSTEMROOT on Windows (RT-03).
	cmd.Env = []string{}
	if runtime.GOOS == "windows" {
		cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	m, err := sandbox.ReadFrame(stdout)
	if ready, ok := m.(*sandbox.Ready); err != nil || !ok || ready.Pid != cmd.Process.Pid {
		t.Fatalf("first frame = %#v, %v, want Ready from pid %d; stderr:\n%s", m, err, cmd.Process.Pid, stderr.String())
	}
	// A frame over 8 MiB ends the helper with the protocol exit code.
	if _, err := stdin.Write([]byte{0xff, 0xff, 0xff, 0xff}); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != sandbox.ExitProtocol {
		t.Fatalf("worker-host after an oversized frame: %v, want exit code %d", err, sandbox.ExitProtocol)
	}
}
