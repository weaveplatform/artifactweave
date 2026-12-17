package sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

const fixtureEnv = "ARTIFACTWEAVE_TEST_ACCESS_FIXTURE"

type accessFixture struct {
	Outside string
	Address string
}

// checkFixture runs only as the test pool's helper. Both the file and listener
// are private synthetic resources created by the parent for this execution.
func checkFixture(fixture string) error {
	var f accessFixture
	if err := json.Unmarshal([]byte(fixture), &f); err != nil {
		return fmt.Errorf("decode helper fixture: %w", err)
	}
	const name = "worker-fixture.txt"
	if err := os.WriteFile(name, []byte("inside"), 0o600); err != nil {
		return fmt.Errorf("create working-directory fixture: %w", err)
	}
	data, err := os.ReadFile(name)
	if err != nil || string(data) != "inside" {
		return fmt.Errorf("working-directory fixture = %q, %v", data, err)
	}
	if _, err := os.ReadFile(f.Outside); !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("outside file: expected permission denial, got %v", err)
	}
	file, err := os.OpenFile(f.Outside, os.O_WRONLY, 0)
	if file != nil {
		_ = file.Close()
	}
	if !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("outside file write: expected permission denial, got %v", err)
	}
	conn, err := net.DialTimeout("tcp4", f.Address, time.Second)
	if conn != nil {
		_ = conn.Close()
	}
	if !networkPermissionDenied(err) {
		return fmt.Errorf("direct TCP: expected permission denial, got %v", err)
	}
	return nil
}

func TestUnitHelperProcessConfinement(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "server-only.txt")
	if err := os.WriteFile(outside, []byte(`"server fixture"`), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	address := listener.Addr().String()
	conn, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	fixture, err := json.Marshal(accessFixture{Outside: outside, Address: address})
	if err != nil {
		t.Fatal(err)
	}
	opts := relaxed()
	if runtime.GOOS == "windows" {
		logFixtureDiagnostics(t.Output(), "unconfined", t.TempDir())
		opts.Log = slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	opts.Env = []string{fixtureEnv + "=" + string(fixture)}
	realPool, _ := newPool(t, opts, "access-fixture")
	prog := compile(t, `export default (context) => context.secrets.get("fixture")`)
	service := func(service string, args json.RawMessage) (json.RawMessage, error) {
		if service != "secrets" || string(args) != `["fixture"]` {
			return nil, fmt.Errorf("unexpected context call %s %s", service, args)
		}
		return os.ReadFile(outside)
	}
	out := run(t, realPool, prog, "mediated", "", service)
	if err := realPool.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	succeeded(t, out, `"server fixture"`)
}

func TestUnitHelperConfinesBeforeStart(t *testing.T) {
	t.Parallel()
	t.Run("host policy", checkNativeConfinementFailure)
	opts := relaxed()
	opts.Env = []string{"GOCOVERDIR=" + filepath.Join(t.TempDir(), "absent")}
	pool, events := newPool(t, opts, "fake")
	limitFailed(t, run(t, pool, compile(t, `export default () => 1`), "unavailable", ""), sandbox.CodeKilled)
	if err := pool.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "resolve worker-host coverage directory for confinement") {
		t.Errorf("readiness after invalid policy directory = %v", err)
	}
	if events := events.all(); len(events) != 0 {
		t.Errorf("helper started or received frames after policy failure: %+v", events)
	}
}
