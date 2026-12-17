package sandbox

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type runningHelper struct {
	process       *os.Process
	stdin, stdout *os.File
	diagnostics   <-chan struct{}
}

// The parent retains only its three pipe ends. Using explicit files lets each OS
// supply its process-creation security attributes while keeping pipe ownership
// and reaping identical on all hosts.
func (policy *poolConfinement) launchHelper(exe string, args []string, dir string, env []string, stderr *stderrLog) (*runningHelper, error) {
	binary, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, fmt.Errorf("resolve worker-host executable: %w", err)
	}
	workDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve worker-host directory: %w", err)
	}
	coverage := ""
	// Only instrumented test pools request a coverage directory. The server
	// supplies no environment entries from its own process.
	for _, entry := range env {
		if path, ok := strings.CutPrefix(entry, "GOCOVERDIR="); ok && path != "" {
			coverage, err = filepath.EvalSymlinks(path)
			if err != nil {
				return nil, fmt.Errorf("resolve worker-host coverage directory for confinement: %w", err)
			}
			break
		}
	}
	var pipes [3][2]*os.File
	for i := range pipes {
		r, w, err := os.Pipe()
		if err != nil {
			for _, pair := range pipes[:i] {
				_ = pair[0].Close()
				_ = pair[1].Close()
			}
			return nil, fmt.Errorf("worker-host pipe: %w", err)
		}
		pipes[i] = [2]*os.File{r, w}
	}
	child := []*os.File{pipes[0][0], pipes[1][1], pipes[2][1]}
	proc, err := policy.startConfined(binary, args, &os.ProcAttr{Dir: workDir, Env: env, Files: child}, coverage)
	for _, f := range child {
		_ = f.Close()
	}
	stdin, stdout, diagnostic := pipes[0][1], pipes[1][0], pipes[2][0]
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = diagnostic.Close()
		return nil, fmt.Errorf("start confined worker-host: %w", err)
	}
	stderr.setPID(proc.Pid)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderr, diagnostic)
		_ = diagnostic.Close()
		stderr.flush()
		close(done)
	}()
	return &runningHelper{process: proc, stdin: stdin, stdout: stdout, diagnostics: done}, nil
}
