package federation_test

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.yaml.in/yaml/v3"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	pushProcessConfig = "ARTIFACTWEAVE_TEST_PUSH_PROCESS_CONFIG"
	pushProcessReady  = "ARTIFACTWEAVE_PUSH_TARGET_READY="
)

type pushProcessOptions struct {
	DataDir   string `yaml:"data_dir"`
	Driver    string `yaml:"driver"`
	DSN       string `yaml:"dsn"`
	MasterKey string `yaml:"master_key"`
}

// TestAccSinglePushTargetProcess is entered only by startPushTarget. It runs
// the production runtime/router in a different OS process, reading its owned
// private configuration file and shutting down when its owner closes stdin.
func TestAccSinglePushTargetProcess(t *testing.T) {
	t.Parallel()
	path := os.Getenv(pushProcessConfig)
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read private target configuration")
	}
	var options pushProcessOptions
	if yaml.Unmarshal(data, &options) != nil {
		t.Fatal("decode private target configuration")
	}
	// Recreate production defaults rather than serializing internal config
	// types whose custom YAML readers accept only operator-facing forms.
	cfg := config.Default()
	cfg.DataDir, cfg.MasterKey = options.DataDir, options.MasterKey
	cfg.Database.Driver, cfg.Database.DSN = options.Driver, options.DSN
	cfg.Bootstrap.AdminPassword = "pw"
	runtime, err := app.OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), harness.AppOptions())
	if err != nil {
		t.Fatal("open target runtime", err) // Output is captured in the owner's private subprocess log.
	}
	t.Cleanup(func() {
		if err := runtime.Close(context.Background()); err != nil {
			t.Error("close target runtime", err)
		}
	})
	for _, receiver := range []struct {
		name    string
		actions accessapi.Actions
	}{
		{"receiver", accessapi.ActionRead | accessapi.ActionWrite | accessapi.ActionDelete | accessapi.ActionAnnotate},
		{"receiver-readonly", accessapi.ActionRead},
	} {
		if err := runtime.Store.Users().Create(t.Context(), accesstest.User{Name: receiver.name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal("create native target receiver", err)
		}
		if err := runtime.Store.Permissions().
			Create(t.Context(), accesstest.Permission{Name: receiver.name + "-target-only", Resources: map[accessapi.ResourceType]accesstest.Resource{
				accessapi.ResourceArtifact: {
					Targets: map[string]accesstest.Target{"target": {}},
					Actions: accesstest.Grants{Users: map[string]accessapi.Actions{receiver.name: receiver.actions}},
				},
			}}); err != nil {
			t.Fatal("grant native receiver authority", err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("listen on owned target loopback")
	}
	server := &http.Server{Handler: pushTargetRouter(runtime), ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if _, err := fmt.Fprintln(os.Stdout, pushProcessReady+"http://"+listener.Addr().String()); err != nil {
		t.Fatal("publish owned target address")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	ctx, cancel := context.WithTimeout(context.Background(), pushTargetDrain)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Error("drain target server", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Error("target server terminated unexpectedly", err)
	}
}

// pushEvidenceFixture is the route of the target process that stores an
// evidence file, at pushEvidenceFixture/<repository>/<path>. The target is
// another process, so its owner cannot call the evidence files port, and
// no client request writes that folder.
const pushEvidenceFixture = "/fixture/evidence/"

// The target drains its requests for pushTargetDrain, then closes its runtime
// and writes its coverage counters; its owner kills it after pushTargetExit.
// Both are far above what a stop takes, because a hosted runner can be more
// than twice as slow as usual and a killed target fails its scenario.
const (
	pushTargetDrain = 30 * time.Second
	pushTargetExit  = time.Minute
)

// pushTargetRouter is the target's production router, with the fixture's
// evidence route beside it. The production router sees every other request
// as it arrived: it is not mounted below another router, which would route
// an escaped path by its decoded form.
func pushTargetRouter(runtime *app.Runtime) http.Handler {
	production := pushRuntimeRouter(runtime)
	fixture := chi.NewRouter()
	fixture.Put(pushEvidenceFixture+"{repository}/*", func(w http.ResponseWriter, r *http.Request) {
		content, err := io.ReadAll(r.Body)
		if err == nil {
			err = runtime.Artifacts.API().EvidenceFiles.Put(r.Context(), artifactsapi.EvidenceFile{
				Repository: chi.URLParam(r, "repository"), Path: chi.URLParam(r, "*"), Content: content, CreatedBy: "evidence",
			})
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, pushEvidenceFixture) {
			fixture.ServeHTTP(w, r)
			return
		}
		production.ServeHTTP(w, r)
	})
}

func pushRuntimeRouter(runtime *app.Runtime) http.Handler {
	return harness.Router(harness.Config{
		Store: runtime.Store, Blobs: runtime.Blobs, Auth: runtime.Auth, Tokens: runtime.Tokens, Keys: runtime.Keys,
		Federation: runtime.Federation, Work: runtime.Work,
		PasswordHash:  support.TestHash,
		RemoteSources: runtime.Artifacts.RemoteSources(), RegistrySources: runtime.Artifacts.RegistrySources(),
		RemoteHTTP: runtime.Artifacts.RemoteHTTP(), VirtualCache: runtime.Artifacts.VirtualCache(),
		Logger: slog.New(slog.DiscardHandler),
	})
}

func startPushTarget(t *testing.T, cfg config.Config) string {
	t.Helper()
	data, err := yaml.Marshal(pushProcessOptions{DataDir: cfg.DataDir, Driver: cfg.Database.Driver, DSN: cfg.Database.DSN, MasterKey: cfg.MasterKey})
	if err != nil {
		t.Fatal("encode private target configuration")
	}
	path := filepath.Join(t.TempDir(), "target.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	args := []string{"-test.run=^TestAccSinglePushTargetProcess$"}
	// Without the owner's -test.gocoverdir a -cover target process writes
	// its counters to a temporary directory it deletes on exit, so none of
	// the target's coverage reached make accept-go's merge.
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+f.Value.String())
	}
	command := exec.CommandContext(ctx, executable, args...)
	// SIGQUIT makes the runtime write every goroutine's stack to the log, which
	// a plain kill leaves empty; WaitDelay kills a target that ignores it.
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGQUIT) }
	command.WaitDelay = 10 * time.Second
	command.Env = append(os.Environ(), pushProcessConfig+"="+path)
	logDir := os.Getenv("ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR")
	if logDir == "" {
		logDir = t.TempDir()
	} else if err := os.MkdirAll(logDir, 0o700); err != nil {
		cancel()
		t.Fatal(err)
	}
	log, err := os.CreateTemp(logDir, "push-target-*.log")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	command.Stderr = log
	output, err := command.StdoutPipe()
	if err != nil {
		cancel()
		_ = log.Close()
		t.Fatal(err)
	}
	input, err := command.StdinPipe()
	if err != nil {
		cancel()
		_ = log.Close()
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		cancel()
		_ = log.Close()
		t.Fatal("start target process")
	}
	ready := make(chan string, 1)
	done := make(chan struct{})
	var exit error
	go func() {
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = fmt.Fprintln(log, line)
			if address, ok := strings.CutPrefix(line, pushProcessReady); ok {
				ready <- address
			}
		}
		exit = command.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = input.Close()
		killed := ""
		select {
		case <-done:
		case <-time.After(pushTargetExit):
			killed = fmt.Sprintf(" (killed after %s)", pushTargetExit)
			cancel()
			<-done
		}
		cancel()
		_ = log.Close()
		if exit != nil {
			t.Errorf("target process exited unsuccessfully: %v%s; inspect its private fixture log %s", exit, killed, filepath.Base(log.Name()))
		}
	})
	select {
	case address := <-ready:
		return address
	case <-done:
		t.Fatal("target process did not become ready; inspect its private fixture log")
	case <-time.After(45 * time.Second):
		cancel()
		t.Fatal("target process startup timed out")
	}
	return ""
}
