package peers

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/test/peertls"
)

// InstanceTest is the test every instance process runs: the test binary
// that calls Start must declare it, calling RunInstance.
//
//	func TestAccPeerInstance(t *testing.T) { peers.RunInstance(t) }
const InstanceTest = "TestAccPeerInstance"

// instanceConfigEnv hands an instance process its configuration file. Only
// processes Start launches carry it.
const instanceConfigEnv = "ARTIFACTWEAVE_PEER_INSTANCE_CONFIG"

// RunInstance is the body of InstanceTest. In the scenario's own process it
// returns at once. In an instance process it loads the configuration Start
// wrote, through config.Load with no environment or flags, so the host's
// ARTIFACTWEAVE_* variables cannot reach it. It opens the production runtime
// with only the peer trust pool supplied by the fixture, then serves until Start
// closes its standard input.
func RunInstance(t *testing.T) {
	RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

// RunInstanceWith keeps RunInstance's strict configuration and stdin shutdown
// while allowing a fixture to register its stream before production serving.
func RunInstanceWith(t *testing.T, run func(context.Context, config.Config, *slog.Logger, app.RuntimeOptions) error) {
	path := os.Getenv(instanceConfigEnv)
	if path == "" {
		return
	}
	cfg, err := config.Load(config.LoadOptions{File: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireMasterKey(); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		stop()
	}()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	roots, err := peertls.LoadRoots(filepath.Join(filepath.Dir(filepath.Dir(path)), "peer.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, cfg, log, app.RuntimeOptions{PeerRootCAs: roots}); err != nil {
		t.Fatal(err)
	}
}

// TestCommand runs one test of this binary with env added to its environment.
// Call collect after the command exits, including a failed command: it moves
// the child's isolated coverage into the parent's profile and reports any
// collection failure separately from the child's exit status.
func TestCommand(ctx context.Context, test string, env ...string) (*exec.Cmd, func() error, error) {
	dir := ""
	if f := flag.Lookup("test.gocoverdir"); f != nil {
		dir = f.Value.String()
	}
	return testCommand(ctx, test, dir, env...)
}

func testCommand(ctx context.Context, test, coverDir string, env ...string) (*exec.Cmd, func() error, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	args := []string{"-test.run=^" + test + "$", "-test.count=1", "-test.v"}
	collect := func() error { return nil }
	if coverDir != "" {
		dir, err := os.MkdirTemp(coverDir, "child-")
		if err != nil {
			return nil, nil, err
		}
		args = append(args, "-test.gocoverdir="+dir)
		collect = func() error { return collectCoverage(coverDir, dir) }
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = append(os.Environ(), env...)
	return cmd, collect, nil
}

// startProcess starts InstanceTest over the configuration at path, with its
// output in log, and returns its standard input, whose closing stops it, and
// a function that kills it. done closes once it has exited and *exit holds
// its result.
func startProcess(log *os.File, test, path string, done chan struct{}, exit *error) (io.WriteCloser, func(), error) {
	ctx, kill := context.WithCancel(context.Background())
	cmd, collect, err := TestCommand(ctx, test, instanceConfigEnv+"="+path)
	if err != nil {
		kill()
		_ = log.Close()
		return nil, nil, err
	}
	cmd.Stdout, cmd.Stderr = log, log
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		kill()
		_ = log.Close()
		return nil, nil, errors.Join(errors.New("start instance process"), err, collect())
	}
	go func() {
		*exit = errors.Join(cmd.Wait(), collect())
		_ = log.Close()
		kill()
		close(done)
	}()
	return stdin, kill, nil
}
