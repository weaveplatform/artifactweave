package sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox/host"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// childEnv makes the test binary a helper the pool starts, since the pool
// empties a helper's environment of everything else: "1" runs the real
// helper (host.Main), "fake" a scripted one for what a real helper never
// does, "silent" one that never sends Ready and "exit" one that exits before
// it.
const childEnv = "ARTIFACTWEAVE_TEST_WORKER_HOST"

func TestMain(m *testing.M) {
	switch os.Getenv(childEnv) {
	case "access-fixture":
		// The same confined process checks native fixture access and then
		// runs the real JavaScript helper over the pool's pipes.
		err := checkFixture(os.Getenv(fixtureEnv))
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
		}
		logFixtureDiagnostics(os.Stderr, "LPAC", ".")
		if err != nil {
			os.Exit(1)
		}
		fallthrough
	case "1":
		os.Exit(host.Main(context.Background(), os.Stdin, os.Stdout))
	case "fake":
		os.Exit(fakeHelper())
	case "silent":
		// Holds its pipes open, as a hung helper would, until killed.
		time.Sleep(time.Hour)
		os.Exit(0)
	case "exit":
		os.Exit(7)
	}
	os.Exit(m.Run())
}

// fakeHelper speaks the protocol with behaviour chosen by each Run's data,
// a JSON string: "stuck" sends a cpu Breach and never a Result, "hang"
// sends nothing, "exit4" exits with sandbox.ExitMemory, "need" answers its
// first Run with NeedProgram and "need-always" every Run, "wrong-id" sends
// a Result for another execution, "noise" writes 100 KiB to standard error
// first, and "call:<service>" makes one context call with the helper's
// environment as its arguments and returns the reply (its value, or its
// error as a string). Anything else is echoed as the value.
func fakeHelper() int {
	if sandbox.WriteFrame(os.Stdout, sandbox.Ready{Pid: os.Getpid()}) != nil {
		return sandbox.ExitProtocol
	}
	asked := map[string]bool{}
	for {
		m, err := sandbox.ReadFrame(os.Stdin)
		if err != nil {
			return 0
		}
		switch m := m.(type) {
		case *sandbox.Shutdown:
			return 0
		case *sandbox.Run:
			if code, stop := fakeRun(m, asked); stop {
				return code
			}
		}
	}
}

// fakeRun answers one Run; stop reports that the helper exits with code.
func fakeRun(run *sandbox.Run, asked map[string]bool) (int, bool) {
	var mode string
	_ = json.Unmarshal(run.Data, &mode)
	res := sandbox.Result{ExecutionID: run.ExecutionID, Value: run.Data}
	switch {
	case mode == "stuck":
		_ = sandbox.WriteFrame(os.Stdout, sandbox.Breach{ExecutionID: run.ExecutionID, Kind: sandbox.BreachCPU})
		time.Sleep(time.Hour)
	case mode == "hang":
		time.Sleep(time.Hour)
	case mode == "exit4":
		return sandbox.ExitMemory, true
	case mode == "need-always", mode == "need" && !asked[run.ExecutionID]:
		asked[run.ExecutionID] = true
		return sandbox.ExitProtocol, sandbox.WriteFrame(os.Stdout, sandbox.NeedProgram{ExecutionID: run.ExecutionID, Hash: run.Hash}) != nil
	case mode == "wrong-id":
		res.ExecutionID = "another"
	case mode == "extra-result":
		if sandbox.WriteFrame(os.Stdout, res) != nil {
			return sandbox.ExitProtocol, true
		}
	case mode == "unassociated-call":
		if sandbox.WriteFrame(os.Stdout, sandbox.Call{CallID: 1, Service: "echo", Method: "echo"}) != nil {
			return sandbox.ExitProtocol, true
		}
		_, _ = readReply()
	case mode == "noise":
		_, _ = os.Stderr.WriteString(strings.Repeat("noise\n", 100<<10/6+1))
	case strings.HasPrefix(mode, "call:"):
		env, _ := json.Marshal(os.Environ())
		call := sandbox.Call{ExecutionID: run.ExecutionID, CallID: 1, Service: strings.TrimPrefix(mode, "call:"), Method: "environ", Args: env}
		if sandbox.WriteFrame(os.Stdout, call) != nil {
			return sandbox.ExitProtocol, true
		}
		reply, ok := readReply()
		if !ok {
			return sandbox.ExitProtocol, true
		}
		res.Value = reply.Value
		if reply.Error != "" {
			res.Value, _ = json.Marshal(reply.Error)
		}
	}
	return sandbox.ExitProtocol, sandbox.WriteFrame(os.Stdout, res) != nil
}

func readReply() (*sandbox.Reply, bool) {
	for {
		m, err := sandbox.ReadFrame(os.Stdin)
		if err != nil {
			return nil, false
		}
		if r, ok := m.(*sandbox.Reply); ok {
			return r, true
		}
	}
}

// recorder keeps a pool's events.
type recorder struct {
	mu     sync.Mutex
	events []sandbox.PoolEvent
}

func (r *recorder) add(e sandbox.PoolEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) all() []sandbox.PoolEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// find returns the events of kind, and of frame when it is set.
func (r *recorder) find(kind, frame string) []sandbox.PoolEvent {
	var out []sandbox.PoolEvent
	for _, e := range r.all() {
		if e.Kind == kind && (frame == "" || e.Frame == frame) {
			out = append(out, e)
		}
	}
	return out
}

// runSent waits for the Run frame of execution id and returns it.
func (r *recorder) runSent(t *testing.T, id string) sandbox.PoolEvent {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for time.Now().Before(end) {
		for _, e := range r.find("send", sandbox.TypeRun) {
			if e.ExecutionID == id {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no Run frame for %s within a minute; events %+v", id, r.all())
	return sandbox.PoolEvent{}
}

// pids are the helper processes the pool started.
func (r *recorder) pids() []int {
	var out []int
	for _, e := range r.find("start", "") {
		out = append(out, e.PID)
	}
	return out
}

// newPool returns a pool whose helpers are this test binary in mode, closed
// at cleanup, which also checks that no helper process remains.
func newPool(t *testing.T, opts sandbox.PoolOptions, mode string) (*sandbox.Pool, *recorder) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts.Executable = exe
	opts.Args = []string{"-test.run=^$"}
	opts.Env = append(opts.Env, childEnv+"="+mode)
	// A -cover test binary writes its counters to GOCOVERDIR when it exits
	// without running its tests, so the helpers' coverage reaches the merge.
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		opts.Env = append(opts.Env, "GOCOVERDIR="+f.Value.String())
	}
	p := sandbox.NewPool(opts)
	rec := &recorder{}
	sandbox.ObservePool(p, rec.add)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
		for _, pid := range rec.pids() {
			if alive(pid) {
				t.Errorf("worker-host %d outlived Close", pid)
			}
		}
	})
	return p, rec
}

// killPID kills process pid from outside the pool, as an operator or the
// OOM killer would, and releases the handle FindProcess opened: on Windows
// a handle left open keeps the exited process's object, and its pid, alive.
func killPID(t *testing.T, pid int) {
	t.Helper()
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Release() }()
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
}

// relaxed are limits a loaded runner never reaches, for the tests that do
// not measure a limit: only the memory cap stays at its default.
func relaxed() sandbox.PoolOptions {
	return sandbox.PoolOptions{Timeout: time.Minute, CallTimeout: time.Minute, CPULimit: time.Minute}
}

func compile(t *testing.T, src string) model.Program {
	t.Helper()
	p, err := sandbox.NewTranspiler(0).Compile(context.Background(), src)
	if err != nil {
		t.Fatalf("compile %q: %v", src, err)
	}
	return p
}

// run executes prog with data as execution id and fails the test on a Go
// error.
func run(t *testing.T, p *sandbox.Pool, prog model.Program, id, data string, svc ...func(string, json.RawMessage) (json.RawMessage, error)) model.RunOutput {
	t.Helper()
	in := model.RunInput{ExecutionID: id, Action: "GENERIC_EVENT"}
	if data != "" {
		in.Data = json.RawMessage(data)
	}
	var services *funcServices
	if len(svc) > 0 {
		services = &funcServices{call: svc[0]}
	}
	var out model.RunOutput
	var err error
	if services != nil {
		out, err = p.Run(context.Background(), prog, in, services)
	} else {
		out, err = p.Run(context.Background(), prog, in, nil)
	}
	if err != nil {
		t.Fatalf("run %s: %v", id, err)
	}
	return out
}

// funcServices answers context calls with a function of the service.
type funcServices struct {
	call func(service string, args json.RawMessage) (json.RawMessage, error)
}

func (f *funcServices) Call(_ context.Context, service, _ string, args json.RawMessage) (json.RawMessage, error) {
	return f.call(service, args)
}

func succeeded(t *testing.T, out model.RunOutput, value string) {
	t.Helper()
	if out.ErrorCode != "" || string(out.Value) != value {
		t.Fatalf("result %s %q value %s, want value %s", out.ErrorCode, out.ErrorMessage, out.Value, value)
	}
}

func failed(t *testing.T, out model.RunOutput, code, message string) {
	t.Helper()
	if out.ErrorCode != code || out.ErrorMessage != message || out.Value != nil {
		t.Fatalf("result %s %q value %s, want %s %q", out.ErrorCode, out.ErrorMessage, out.Value, code, message)
	}
}

func limitFailed(t *testing.T, out model.RunOutput, code string) {
	t.Helper()
	_, message := sandbox.ErrorFor(code)
	failed(t, out, code, message)
}

// waitAndEcho waits data milliseconds and returns data.
const waitAndEcho = "export default async (context, data) => { await context.wait(data); return data }"

func TestUnitPoolConcurrencyAndQueueTimeout(t *testing.T) {
	t.Parallel()
	prog := compile(t, waitAndEcho)
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		opts := relaxed()
		opts.Hosts, opts.QueueTimeout = 2, time.Second
		p, rec := newPool(t, opts, "1")
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { succeeded(t, run(t, p, prog, "long-"+strconv.Itoa(i), "3000"), "3000") })
		}
		rec.runSent(t, "long-0")
		rec.runSent(t, "long-1")
		out := run(t, p, prog, "third", "0")
		limitFailed(t, out, sandbox.CodeQueueTimeout)
		// The pool's own measure of the wait, which a loaded runner can
		// only lengthen by its timer's latency.
		if out.Queued < time.Second || out.Queued > 2*time.Second {
			t.Fatalf("queue timeout after %v, want about 1s", out.Queued)
		}
		if out.Ran != 0 || out.CPU != 0 {
			t.Fatalf("a timed-out execution ran for %v", out.Ran)
		}
		wg.Wait()
		for _, e := range rec.find("send", sandbox.TypeRun) {
			if e.ExecutionID == "third" {
				t.Fatal("the timed-out execution was sent to a helper")
			}
		}
		if n := len(rec.pids()); n != 2 {
			t.Fatalf("%d helpers started, want 2", n)
		}
	})
	// A queue deadline the engine set (its single-flight wait used part of
	// the queue timeout) ends the wait before the pool's own timeout.
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		opts := relaxed()
		opts.Hosts, opts.QueueTimeout = 1, time.Minute
		p, rec := newPool(t, opts, "1")
		done := make(chan struct{})
		go func() {
			defer close(done)
			succeeded(t, run(t, p, prog, "long", "3000"), "3000")
		}()
		rec.runSent(t, "long")
		out, err := p.Run(t.Context(), prog, model.RunInput{
			ExecutionID: "late", Action: "GENERIC_EVENT",
			Data: json.RawMessage("0"), QueueDeadline: time.Now().Add(200 * time.Millisecond),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		limitFailed(t, out, sandbox.CodeQueueTimeout)
		if out.Queued >= time.Minute {
			t.Fatalf("waited %v, the pool's whole queue timeout", out.Queued)
		}
		<-done
	})
	t.Run("waits", func(t *testing.T) {
		t.Parallel()
		opts := relaxed()
		opts.Hosts = 2
		p, rec := newPool(t, opts, "1")
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { succeeded(t, run(t, p, prog, "first-"+strconv.Itoa(i), "1000"), "1000") })
		}
		rec.runSent(t, "first-0")
		rec.runSent(t, "first-1")
		out := run(t, p, prog, "third", "0")
		succeeded(t, out, "0")
		if out.Queued < 500*time.Millisecond {
			t.Fatalf("the third execution queued for %v, want it to wait for a running one", out.Queued)
		}
		wg.Wait()
		if n := len(rec.pids()); n != 2 {
			t.Fatalf("%d helpers started, want 2", n)
		}
	})
}

func TestUnitPoolPayloadLimits(t *testing.T) {
	t.Parallel()
	p, rec := newPool(t, relaxed(), "1")
	echo := compile(t, "export default async (context, data) => data")
	// A JSON string of 100 KiB + 1 bytes, quotes included.
	over := `"` + strings.Repeat("x", 100<<10-1) + `"`
	_, message := sandbox.ErrorFor(sandbox.CodePayloadTooLarge)
	failed(t, run(t, p, echo, "in-over", over), sandbox.CodePayloadTooLarge, message)
	if events := rec.all(); len(events) != 0 {
		t.Fatalf("an oversized payload used a helper: %+v", events)
	}
	limit := `"` + strings.Repeat("x", 100<<10-2) + `"`
	succeeded(t, run(t, p, echo, "in-limit", limit), limit)
	repeat := compile(t, "export default async (context, data) => 'x'.repeat(data)")
	// The value's JSON is the string and its two quotes.
	succeeded(t, run(t, p, repeat, "out-limit", strconv.Itoa(100<<10-2)), `"`+strings.Repeat("x", 100<<10-2)+`"`)
	failed(t, run(t, p, repeat, "out-over", strconv.Itoa(100<<10-1)), sandbox.CodePayloadTooLarge, message)
}

// liveHeap returns this process's live heap after a collection.
func liveHeap() uint64 {
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// TestUnitPoolServerHeapUnaffected is not parallel: it measures the test
// process's heap, which a parallel test would add to.
func TestUnitPoolServerHeapUnaffected(t *testing.T) {
	opts := relaxed()
	opts.Hosts = 1
	p, _ := newPool(t, opts, "1")
	p.SetActive(true)
	ok := compile(t, "export default async () => 'ok'")
	succeeded(t, run(t, p, ok, "warm", ""), `"ok"`)
	retain := compile(t, `export default async (context) => {
		const keep = [];
		for (let i = 0; i < 200; i++) keep.push(new ArrayBuffer(1 << 20));
		for (;;) await context.wait(10);
	}`)
	before := liveHeap()
	out := run(t, p, retain, "retain", "")
	after := liveHeap()
	limitFailed(t, out, sandbox.CodeMemoryLimit)
	if after > before && after-before >= 4<<20 {
		t.Fatalf("server live heap grew by %d bytes across the execution, want under 4 MiB", after-before)
	}
	succeeded(t, run(t, p, ok, "next", ""), `"ok"`)
}

// TestUnitPoolKillsAfterBreach is not parallel, so the package's other
// helpers do not compete for the CPU while it measures the grace.
func TestUnitPoolKillsAfterBreach(t *testing.T) {
	opts := relaxed()
	opts.Hosts = 1
	p, rec := newPool(t, opts, "fake")
	p.SetActive(true)
	prog := compile(t, "export default async () => 1")
	limitFailed(t, run(t, p, prog, "stuck", `"stuck"`), sandbox.CodeCPULimit)
	breaches, kills := rec.find("breach", ""), rec.find("kill", "")
	if len(breaches) != 1 || len(kills) != 1 || kills[0].PID != breaches[0].PID {
		t.Fatalf("breaches %+v, kills %+v, want one of each for one helper", breaches, kills)
	}
	// Measured from the Breach's receipt to the kill, both in the pool,
	// so the helper's start and the run's own time are not counted. The
	// helper gets the whole 100 ms grace and is killed when it ends; the
	// 50 ms above it is only the grace timer's firing latency.
	gap := kills[0].At.Sub(breaches[0].At)
	t.Logf("killed %v after the Breach", gap)
	if gap < 100*time.Millisecond || gap > 150*time.Millisecond {
		t.Fatalf("killed %v after the Breach, want at its 100 ms grace", gap)
	}
	succeeded(t, run(t, p, prog, "next", `"ok"`), `"ok"`)
	runs := rec.find("send", sandbox.TypeRun)
	if runs[len(runs)-1].PID == breaches[0].PID {
		t.Fatal("the next execution ran on the killed helper")
	}
}

func TestUnitPoolReplacesExitedHelper(t *testing.T) {
	t.Parallel()
	t.Run("killed", func(t *testing.T) {
		t.Parallel()
		opts := relaxed()
		opts.Hosts = 1
		p, rec := newPool(t, opts, "1")
		p.SetActive(true)
		prog := compile(t, waitAndEcho)
		done := make(chan model.RunOutput, 1)
		go func() { done <- run(t, p, prog, "victim", "60000") }()
		victim := rec.runSent(t, "victim").PID
		killPID(t, victim)
		limitFailed(t, <-done, sandbox.CodeKilled)
		succeeded(t, run(t, p, prog, "next", "0"), "0")
		if rec.runSent(t, "next").PID == victim {
			t.Fatal("the next execution ran on the killed helper")
		}
	})
	t.Run("memory exit", func(t *testing.T) {
		t.Parallel()
		opts := relaxed()
		opts.Hosts = 1
		p, rec := newPool(t, opts, "fake")
		prog := compile(t, "export default async () => 1")
		limitFailed(t, run(t, p, prog, "exit4", `"exit4"`), sandbox.CodeMemoryLimit)
		succeeded(t, run(t, p, prog, "next", `"ok"`), `"ok"`)
		if rec.runSent(t, "next").PID == rec.runSent(t, "exit4").PID {
			t.Fatal("the next execution ran on the exited helper")
		}
	})
}

func TestUnitPoolRecycle(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts, opts.RecycleAfter = 1, 3
	p, rec := newPool(t, opts, "1")
	p.SetActive(true)
	prog := compile(t, waitAndEcho)
	var pids []int
	for i := range 4 {
		id := "run-" + strconv.Itoa(i)
		succeeded(t, run(t, p, prog, id, "0"), "0")
		pids = append(pids, rec.runSent(t, id).PID)
	}
	if pids[0] != pids[1] || pids[1] != pids[2] || pids[3] == pids[2] {
		t.Fatalf("helper pids %v, want three runs on one helper and the fourth on another", pids)
	}
}

func TestUnitPoolLoadsProgramOnce(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	p, rec := newPool(t, opts, "1")
	p.SetActive(true)
	prog := compile(t, waitAndEcho)
	succeeded(t, run(t, p, prog, "one", "1"), "1")
	succeeded(t, run(t, p, prog, "two", "2"), "2")
	if rec.runSent(t, "one").PID != rec.runSent(t, "two").PID {
		t.Fatal("the two executions ran on different helpers")
	}
	if loads := rec.find("send", sandbox.TypeLoad); len(loads) != 1 {
		t.Fatalf("%d Load frames, want 1", len(loads))
	}
}

func TestUnitPoolCloseDrainsAndReaps(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 2
	p, rec := newPool(t, opts, "1")
	p.SetActive(true)
	prog := compile(t, waitAndEcho)
	done := make(chan model.RunOutput, 1)
	go func() { done <- run(t, p, prog, "in-flight", "1000") }()
	rec.runSent(t, "in-flight")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	succeeded(t, <-done, "1000")
	failed(t, run(t, p, prog, "late", "0"), sandbox.CodeKilled, sandbox.ClosingMessage)
	if err := p.Ready(ctx); err == nil {
		t.Fatal("a closed pool reports ready")
	}
	for _, pid := range rec.pids() {
		if alive(pid) {
			t.Fatalf("worker-host %d outlived Close", pid)
		}
	}
	// A pool closed while executions overrun kills them at ctx's end.
	p2, rec2 := newPool(t, opts, "1")
	done2 := make(chan model.RunOutput, 1)
	go func() { done2 <- run(t, p2, prog, "overrun", "60000") }()
	rec2.runSent(t, "overrun")
	short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelShort()
	if err := p2.Close(short); err != nil {
		t.Fatal(err)
	}
	limitFailed(t, <-done2, sandbox.CodeKilled)
	for _, pid := range rec2.pids() {
		if alive(pid) {
			t.Fatalf("worker-host %d outlived Close", pid)
		}
	}
}

// TestUnitPoolEmptiesEnvironment is not parallel: it sets a variable in
// the test process.
func TestUnitPoolEmptiesEnvironment(t *testing.T) {
	const marker = "ARTIFACTWEAVE_TEST_SERVER_SECRET"
	t.Setenv(marker, "server-only")
	helper, _ := newPool(t, relaxed(), "1")
	env := compile(t, "export default async () => typeof process === 'undefined' ? 'no process' : JSON.stringify(process.env)")
	succeeded(t, run(t, helper, env, "process-env", ""), `"no process"`)
	fake, _ := newPool(t, relaxed(), "fake")
	var seen []string
	out := run(t, fake, env, "environ", `"call:env"`, func(_ string, args json.RawMessage) (json.RawMessage, error) {
		if err := json.Unmarshal(args, &seen); err != nil {
			return nil, err
		}
		return json.RawMessage(`"received"`), nil
	})
	succeeded(t, out, `"received"`)
	for _, v := range seen {
		name, _, _ := strings.Cut(v, "=")
		switch name {
		case childEnv, "GOCOVERDIR":
		case "SYSTEMROOT":
			if runtime.GOOS != "windows" {
				t.Errorf("helper environment has %s", v)
			}
		default:
			t.Errorf("helper environment has the server's %s", v)
		}
	}
	if len(seen) == 0 {
		t.Fatal("the helper reported no environment, not even its mode")
	}
}

func TestUnitPoolAnswersContextCalls(t *testing.T) {
	t.Parallel()
	p, _ := newPool(t, relaxed(), "fake")
	prog := compile(t, "export default async () => 1")
	// Without services, a call is answered with an error.
	succeeded(t, run(t, p, prog, "none", `"call:svc"`), `"no context services for this execution"`)
	failing := func(string, json.RawMessage) (json.RawMessage, error) { return nil, errors.New("service failed") }
	succeeded(t, run(t, p, prog, "failing", `"call:svc"`, failing), `"service failed"`)
	huge := func(string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"` + strings.Repeat("x", sandbox.MaxFrame) + `"`), nil
	}
	out := run(t, p, prog, "huge", `"call:svc"`, huge)
	if !strings.Contains(string(out.Value), "frame limit") {
		t.Fatalf("an oversized reply answered %s, want the frame-limit error", out.Value)
	}
}

// Each service stays in Call until the test answers it or the execution ends.
// This lets the test observe exactly which calls crossed the pool boundary.
type controlledContextCalls chan contextCall

type contextCall struct {
	service  string
	finish   chan error
	returned chan struct{}
}

func (calls controlledContextCalls) Call(ctx context.Context, service, _ string, _ json.RawMessage) (json.RawMessage, error) {
	call := contextCall{service: service, finish: make(chan error, 1), returned: make(chan struct{})}
	defer close(call.returned)
	select {
	case calls <- call:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case err := <-call.finish:
		return json.RawMessage(`{"status":200}`), err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type contextRunResult struct {
	out model.RunOutput
	err error
}

func startContextRun(ctx context.Context, p *sandbox.Pool, prog model.Program, id string, calls controlledContextCalls) <-chan contextRunResult {
	done := make(chan contextRunResult, 1)
	go func() {
		out, err := p.Run(ctx, prog, model.RunInput{ExecutionID: id}, calls)
		done <- contextRunResult{out: out, err: err}
	}()
	return done
}

func eightContextCalls(t *testing.T, ctx context.Context, entered controlledContextCalls) []contextCall {
	t.Helper()
	var calls []contextCall
	for range 8 {
		select {
		case call := <-entered:
			calls = append(calls, call)
		case <-ctx.Done():
			t.Fatalf("only %d of eight context calls started: %v", len(calls), ctx.Err())
		}
	}
	return calls
}

// The fixtures use both asynchronous clients; every reply comes from the
// controlled service, and no HTTP request is made.
const eightRequests = `const calls = Array.from({length: 8}, (_, i) =>
	(i % 2 ? ctx.clients.platformHttp : ctx.clients.axios).get("/fixture")
		.then(response => response.status, error => error.message));`

const oneRequest = `export default async (ctx) => (await ctx.clients.platformHttp.get("/fixture")).status`

func healthyContextRun(t *testing.T, p *sandbox.Pool) {
	t.Helper()
	answer := func(string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"status":200}`), nil
	}
	succeeded(t, run(t, p, compile(t, oneRequest), "healthy", "", answer), "200")
}

func TestUnitWorkerContextCallBound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	opts := relaxed()
	opts.Hosts = 2
	p, rec := newPool(t, opts, "1")
	replied := make(chan struct{})
	var firstReply sync.Once
	sandbox.ObservePool(p, func(e sandbox.PoolEvent) {
		rec.add(e)
		if e.Kind == "send" && e.Frame == sandbox.TypeReply {
			firstReply.Do(func() { close(replied) })
		}
	})
	prog := compile(t, `export default async (ctx) => {`+eightRequests+`
		const extra = await ctx.clients.platformHttp.get("/extra").then(() => "admitted", error => error.message);
		return [extra, await Promise.all(calls)];
	}`)
	entered := make(controlledContextCalls)
	done := startContextRun(ctx, p, prog, "at-capacity", entered)
	calls := eightContextCalls(t, ctx, entered)
	count := map[string]int{}
	for _, call := range calls {
		count[call.service]++
	}
	if count["platform"] != 4 || count["axios"] != 4 {
		t.Fatalf("admitted calls by service: %v", count)
	}
	select {
	case <-replied: // All eight services are held, so only the refusal can have been sent.
	case call := <-entered:
		t.Fatalf("additional %s service call started at capacity", call.service)
	case <-ctx.Done():
		t.Fatal("no reply while all eight services were held")
	}
	healthyContextRun(t, p) // Another execution has its own capacity.
	for _, call := range calls {
		call.finish <- nil
	}
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	succeeded(t, result.out, `["too many requests in flight",[200,200,200,200,200,200,200,200]]`)
}

func TestUnitWorkerContextCallCapacityRecovery(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	p, _ := newPool(t, opts, "1")
	p.SetActive(true)
	prog := compile(t, `export default async (ctx) => {`+eightRequests+`
		const first = await Promise.race(calls);
		const next = await ctx.clients.platformHttp.get("/replacement");
		await Promise.all(calls);
		return [first, next.status];
	}`)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, `[200,200]`},
		{"service error", errors.New("service failed"), `["service failed",200]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			entered := make(controlledContextCalls)
			done := startContextRun(ctx, p, prog, tc.name, entered)
			calls := eightContextCalls(t, ctx, entered)
			calls[0].finish <- tc.err
			select {
			case replacement := <-entered:
				replacement.finish <- nil
			case <-ctx.Done():
				t.Fatal("the next call could not reuse the released slot")
			}
			for _, call := range calls[1:] {
				call.finish <- nil
			}
			result := <-done
			if result.err != nil {
				t.Fatal(result.err)
			}
			succeeded(t, result.out, tc.want)
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	entered := make(controlledContextCalls)
	done := startContextRun(ctx, p, prog, "cancelled", entered)
	calls := eightContextCalls(t, ctx, entered)
	cancel()
	if result := <-done; !errors.Is(result.err, context.Canceled) {
		t.Fatalf("cancelled execution: %v", result.err)
	}
	for _, call := range calls {
		<-call.returned
	}
	healthyContextRun(t, p)
}

func TestUnitPoolConcurrentContextCalls(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	p, rec := newPool(t, opts, "1")
	p.SetActive(true)
	prog := compile(t, `export default async (context) => {
		const client = context.clients.platformHttp;
		const replies = await Promise.all([client.get("/first"), client.get("/second")]);
		return replies.map(reply => reply.data);
	}`)
	echo := func(_ string, args json.RawMessage) (json.RawMessage, error) {
		var fields []json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil || len(fields) != 4 {
			return nil, errors.New("invalid platformHttp arguments")
		}
		return json.RawMessage(`{"status":200,"data":` + string(fields[1]) + `}`), nil
	}
	for _, id := range []string{"first", "next"} {
		succeeded(t, run(t, p, prog, id, "", echo), `["/first","/second"]`)
	}
	if starts := rec.pids(); len(starts) != 1 {
		t.Fatalf("helpers started = %v, want both executions on one helper", starts)
	}
}

func TestUnitPoolStartFailures(t *testing.T) {
	t.Parallel()
	prog := compile(t, "export default async () => 1")
	t.Run("missing executable", func(t *testing.T) {
		t.Parallel()
		p := sandbox.NewPool(sandbox.PoolOptions{Executable: "artifactweave-no-such-binary-" + strconv.Itoa(os.Getpid())})
		t.Cleanup(func() { _ = p.Close(context.Background()) })
		limitFailed(t, run(t, p, prog, "missing", ""), sandbox.CodeKilled)
		if err := p.Ready(context.Background()); err == nil {
			t.Fatal("a pool whose helpers cannot start reports ready")
		}
	})
	for _, mode := range []string{"silent", "exit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			opts := relaxed()
			opts.Hosts = 1
			p, rec := newPool(t, opts, mode)
			sandbox.SetReadyTimeout(p, 200*time.Millisecond)
			limitFailed(t, run(t, p, prog, mode, ""), sandbox.CodeKilled)
			if err := p.Ready(context.Background()); err == nil {
				t.Fatal("a pool whose helpers cannot start reports ready")
			}
			if n := len(rec.find("send", "")); n != 0 {
				t.Fatalf("%d frames sent to helpers that never became ready", n)
			}
			if mode == "silent" {
				if n := len(rec.find("kill", "")); n != 3 {
					t.Fatalf("%d silent helpers killed, want 3 starts", n)
				}
			}
		})
	}
}

func TestUnitPoolContextCancelled(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	p, rec := newPool(t, opts, "1")
	prog := compile(t, waitAndEcho)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx, prog, model.RunInput{ExecutionID: "running", Data: json.RawMessage("60000")}, nil)
		done <- err
	}()
	rec.runSent(t, "running")
	queued := make(chan error, 1)
	qctx, qcancel := context.WithCancel(context.Background())
	go func() {
		_, err := p.Run(qctx, prog, model.RunInput{ExecutionID: "queued", Data: json.RawMessage("0")}, nil)
		queued <- err
	}()
	time.Sleep(50 * time.Millisecond)
	qcancel()
	if err := <-queued; !errors.Is(err, context.Canceled) {
		t.Fatalf("queued run cancelled: %v, want context.Canceled", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("running run cancelled: %v, want context.Canceled", err)
	}
	succeeded(t, run(t, p, prog, "next", "0"), "0")
}

func TestUnitPoolHelperFaults(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts, opts.Timeout = 1, 300*time.Millisecond
	p, rec := newPool(t, opts, "fake")
	p.SetActive(true)
	prog := compile(t, "export default async () => 1")
	// An evicted program is loaded again and the Run retried once.
	succeeded(t, run(t, p, prog, "need", `"need"`), `"need"`)
	if loads := rec.find("send", sandbox.TypeLoad); len(loads) != 2 {
		t.Fatalf("%d Load frames, want the first and the one NeedProgram asked for", len(loads))
	}
	limitFailed(t, run(t, p, prog, "need-always", `"need-always"`), sandbox.CodeKilled)
	limitFailed(t, run(t, p, prog, "wrong-id", `"wrong-id"`), sandbox.CodeKilled)
	// No Breach and no Result: the deadline's own backstop kills it.
	limitFailed(t, run(t, p, prog, "hang", `"hang"`), sandbox.CodeExecutionTimeout)
	// Standard error past 64 KiB is cut, and the helper runs on.
	succeeded(t, run(t, p, prog, "noise", `"noise"`), `"noise"`)
	succeeded(t, run(t, p, prog, "after", `"after"`), `"after"`)
	if kills := rec.find("kill", ""); len(kills) != 3 {
		t.Fatalf("%d helpers killed, want 3", len(kills))
	}
}

func TestUnitPoolMessageFaultRecovery(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 1
	p, rec := newPool(t, opts, "fake")
	killed := make(chan int, 2)
	replyRecorded := make(chan struct{}, 1)
	publishReply := make(chan struct{})
	releaseReply := sync.OnceFunc(func() { close(publishReply) })
	defer releaseReply()
	sandbox.ObservePool(p, func(e sandbox.PoolEvent) {
		reply := e.Kind == "send" && e.Frame == sandbox.TypeReply
		if reply {
			// The helper has the frame already. Delay only the test's
			// observation so the result can arrive before the event.
			<-publishReply
		}
		rec.add(e)
		if reply {
			select {
			case replyRecorded <- struct{}{}:
			default:
			}
		}
		if e.Kind == "kill" {
			select {
			case killed <- e.PID:
			default:
			}
		}
	})
	p.SetActive(true)
	prog := compile(t, "export default async (context, data) => data")
	var calls atomic.Int32
	svc := func(string, json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage(`"ok"`), nil
	}
	limitFailed(t, run(t, p, prog, "first", `"unassociated-call"`, svc), sandbox.CodeKilled)
	succeeded(t, run(t, p, prog, "next", `"call:echo"`, svc), `"ok"`)
	if replies := rec.find("send", sandbox.TypeReply); len(replies) != 0 {
		t.Fatalf("recorded context replies before releasing the observer: %+v", replies)
	}
	t.Log("the next execution returned its reply value before the observer recorded it")
	releaseReply()
	select {
	case <-replyRecorded:
	case <-time.After(10 * time.Second):
		t.Fatalf("the next execution's reply was not recorded; events: %+v", rec.all())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("context service called %d times, want once in the next execution", got)
	}
	first, next := rec.runSent(t, "first"), rec.runSent(t, "next")
	if kills := rec.find("kill", ""); len(kills) != 1 || kills[0].PID != first.PID || first.PID == next.PID {
		t.Fatalf("kills = %+v, first PID %d, next PID %d, want only the first helper replaced", kills, first.PID, next.PID)
	}
	<-killed
	succeeded(t, run(t, p, prog, "finished", `"extra-result"`), `"extra-result"`)
	select {
	case pid := <-killed:
		if pid != next.PID {
			t.Fatalf("killed idle helper %d, want %d", pid, next.PID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the idle helper's second result went undetected")
	}
	succeeded(t, run(t, p, prog, "after-idle-fault", `"ok"`), `"ok"`)
	// Close joins all reply senders before we count, so a late extra
	// observation cannot escape the exact count.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if replies := rec.find("send", sandbox.TypeReply); len(replies) != 1 || replies[0].PID != next.PID {
		t.Fatalf("context replies = %+v, want only the next execution's reply", replies)
	}
	t.Logf("recorded exactly one reply from the next helper (PID %d)", next.PID)
}

func TestUnitPoolResultCarriesLogs(t *testing.T) {
	t.Parallel()
	p, _ := newPool(t, relaxed(), "1")
	prog := compile(t, "export default async () => { console.warn('careful'); return 1 }")
	out := run(t, p, prog, "logs", "")
	succeeded(t, out, "1")
	if len(out.Logs) != 1 || out.Logs[0].Level != "warn" || out.Logs[0].Message != "careful" {
		t.Fatalf("logs %+v, want one warn entry", out.Logs)
	}
	if out.Ran <= 0 {
		t.Fatalf("ran for %v", out.Ran)
	}
}

func TestUnitPoolSetActive(t *testing.T) {
	t.Parallel()
	opts := relaxed()
	opts.Hosts = 2
	p, rec := newPool(t, opts, "fake")
	p.SetActive(true)
	started := waitPIDs(t, rec, 2)
	// An idle helper that exits is replaced while the pool is active.
	killPID(t, started[0])
	waitPIDs(t, rec, 3)
	if err := p.Ready(context.Background()); err != nil {
		t.Fatalf("an active pool is not ready: %v", err)
	}
	p.SetActive(false)
	end := time.Now().Add(time.Minute)
	for _, pid := range rec.pids() {
		for alive(pid) && time.Now().Before(end) {
			time.Sleep(10 * time.Millisecond)
		}
		if alive(pid) {
			t.Fatalf("worker-host %d still runs after SetActive(false)", pid)
		}
	}
}

// waitPIDs waits until n helpers have started and returns their pids.
func waitPIDs(t *testing.T, rec *recorder, n int) []int {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for time.Now().Before(end) {
		if pids := rec.pids(); len(pids) >= n {
			return pids
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d helpers started within a minute, want %d", len(rec.pids()), n)
	return nil
}
