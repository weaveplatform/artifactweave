package host

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/buildinfo"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The in-process tests run host.Main's loop over pipes in the test process,
// one at a time: debug.SetMemoryLimit and process CPU time are per process.

func TestUnitHostRunsDefaultExport(t *testing.T) {
	c, h := startInProcess(t)
	p := compile(t, "export default async (context, data) => ({echo: data.x})")
	succeeded(t, c.execute(p, `{"x":1}`, relaxed(), false), `{"echo":1}`)
	// The same hash again, with no Load: the helper runs its cached program.
	succeeded(t, c.execute(p, `{"x":2}`, relaxed(), false), `{"echo":2}`)
	if c.loads != 1 {
		t.Fatalf("%d Load frames for two runs of one program, want 1", c.loads)
	}
	// A synchronous default export's value is the result, and a missing
	// result is no value.
	succeeded(t, c.execute(compile(t, "export default (context, data) => [data, 2]"), `"a"`, relaxed(), false), `["a",2]`)
	succeeded(t, c.execute(compile(t, "export default async () => {}"), "", relaxed(), false), ``)
	succeeded(t, c.execute(compile(t, "export default () => () => 1"), "", relaxed(), false), ``)
	// A thenable is awaited as a promise is.
	succeeded(t, c.execute(compile(t, "export default () => ({then(r) { r(3) }})"), "", relaxed(), false), `3`)
	if code := c.shutdown(); code != 0 {
		t.Fatalf("exit code after Shutdown = %d, want 0", code)
	}
	if h.programs.compiles != 5 {
		t.Fatalf("%d compiles for five programs, want 5", h.programs.compiles)
	}
}

func TestUnitHostReady(t *testing.T) {
	c, _ := startInProcess(t)
	if r := c.readyFrame; r.Version != buildinfo.Version() || r.Pid != os.Getpid() {
		t.Fatalf("Ready = %+v, want version %s and pid %d", r, buildinfo.Version(), os.Getpid())
	}
	// Main is the production entry: it ends with 0 at once on Shutdown.
	var shutdown, out bytes.Buffer
	if err := sandbox.WriteFrame(&shutdown, sandbox.Shutdown{}); err != nil {
		t.Fatal(err)
	}
	if code := Main(t.Context(), &shutdown, &out); code != 0 {
		t.Fatalf("Main exit code after Shutdown = %d, want 0", code)
	}
	if m, err := sandbox.ReadFrame(&out); err != nil || m.FrameType() != sandbox.TypeReady {
		t.Fatalf("Main's first frame = %v, %v, want Ready", m, err)
	}
	child := startChild(t)
	if r := child.readyFrame; r.Version != buildinfo.Version() || r.Pid == os.Getpid() || r.Pid <= 0 {
		t.Fatalf("child Ready = %+v, want version %s and the child's pid", r, buildinfo.Version())
	}
	if code := child.shutdown(); code != 0 {
		t.Fatalf("child exit code after Shutdown = %d, want 0", code)
	}
}

func TestUnitHostFreshRuntimePerExecution(t *testing.T) {
	c, _ := startInProcess(t)
	p := compile(t, `export default async () => {
		const seen = typeof globalThis.leak + "/" + typeof Array.prototype.leak;
		globalThis.leak = 1;
		Array.prototype.leak = 1;
		JSON.stringify = () => "tampered";
		return seen;
	}`)
	for range 2 {
		succeeded(t, c.execute(p, "", relaxed(), false), `"undefined/undefined"`)
	}
}

func TestUnitHostConsoleCapture(t *testing.T) {
	c, _ := startInProcess(t)
	before := time.Now().UTC()
	out := c.execute(compile(t, `export default async () => {
		console.log("a", {b: 1});
		console.info(1, true, null, undefined);
		console.warn(new Error("e"), () => 1);
		const cyclic = {}; cyclic.self = cyclic;
		console.error(cyclic, [1, "x"], 10n);
		console.debug({toJSON() { return undefined }});
	}`), "", relaxed(), false)
	succeeded(t, out, ``)
	want := []sandbox.LogEntry{
		{Level: "log", Message: `a {"b":1}`},
		{Level: "info", Message: "1 true null undefined"},
		{Level: "warn", Message: "Error: e () => 1"},
		{Level: "error", Message: `[object Object] [1,"x"] 10`},
		{Level: "debug", Message: "[object Object]"},
	}
	if len(out.res.Logs) != len(want) {
		t.Fatalf("logs = %+v, want %d entries", out.res.Logs, len(want))
	}
	for i, e := range out.res.Logs {
		if e.Level != want[i].Level || e.Message != want[i].Message {
			t.Errorf("log %d = %s %q, want %s %q", i, e.Level, e.Message, want[i].Level, want[i].Message)
		}
		if e.Time.Before(before.Add(-time.Second)) || e.Time.After(time.Now().Add(time.Second)) {
			t.Errorf("log %d time %v outside the execution", i, e.Time)
		}
	}

	// 100 KiB of messages are kept; the next entry is replaced by the
	// marker and later ones are dropped.
	out = c.execute(compile(t, `export default async () => {
		const line = "x".repeat(1023);
		for (let i = 0; i < 150; i++) console.log(line + (i % 10));
	}`), "", relaxed(), false)
	succeeded(t, out, ``)
	logs := out.res.Logs
	if len(logs) != 101 {
		t.Fatalf("%d log entries, want 100 and the marker", len(logs))
	}
	if last := logs[100]; last.Level != "warn" || last.Message != "log truncated" {
		t.Fatalf("last entry = %s %q, want the truncation marker", last.Level, last.Message)
	}
	size := 0
	for _, e := range logs[:100] {
		size += len(e.Message)
	}
	if size != 100<<10 {
		t.Fatalf("%d bytes of messages kept, want %d", size, 100<<10)
	}
}

func TestUnitHostScriptErrors(t *testing.T) {
	c, _ := startInProcess(t)
	for _, tc := range []struct {
		name, src, message string
	}{
		{"thrown", `export default () => { throw new Error("x") }`, "x"},
		{"thrown in async", `export default async () => { throw new Error("x") }`, "x"},
		{"rejected", `export default () => Promise.reject(new Error("x"))`, "x"},
		{"after await", `export default async (context) => { await context.wait(1); throw new TypeError("x") }`, "x"},
		{"thrown string", `export default () => { throw "s" }`, "s"},
		{"thrown object", `export default () => { throw {toString() { return "o" }} }`, "o"},
		{"unprintable", `export default () => { throw {toString() { throw 1 }} }`, "uncaught exception"},
		{"top level", `throw new Error("top"); export default () => 1`, "top"},
		{"not a function", `export default 42`, notFunctionMessage},
		{"result not JSON", `export default () => ({n: 1n})`, "Do not know how to serialize a BigInt"},
		{"failed call", `export default async (context) => context.echo("fail")`, "echo failed"},
		{"failed blocking call", `export default (context) => context.echoSync("fail")`, "echo failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed(t, c.execute(compile(t, tc.src), "", relaxed(), false), sandbox.CodeScriptError, tc.message)
		})
	}

	// A Load goja cannot parse fails each Run of it.
	c.send(&sandbox.Load{Hash: "bad", JS: "function ("})
	out := c.execute(model.Program{Hash: "bad"}, "", relaxed(), false)
	if out.res.ErrorCode != sandbox.CodeScriptError || !strings.HasPrefix(out.res.ErrorMessage, "compile worker program: ") {
		t.Fatalf("run of an unparsable program = %s %q", out.res.ErrorCode, out.res.ErrorMessage)
	}

	// With Debug set, the stack goes to the logs.
	out = c.execute(compile(t, "function inner() { throw new Error(\"x\") }\nexport default () => inner()"), "", relaxed(), true)
	failed(t, out, sandbox.CodeScriptError, "x")
	if len(out.res.Logs) != 1 || out.res.Logs[0].Level != "error" || !strings.Contains(out.res.Logs[0].Message, "at inner") {
		t.Fatalf("debug logs = %+v, want the stack through inner", out.res.Logs)
	}
	out = c.execute(compile(t, `export default async () => Promise.reject(new Error("r"))`), "", relaxed(), true)
	failed(t, out, sandbox.CodeScriptError, "r")
	if len(out.res.Logs) != 1 || !strings.Contains(out.res.Logs[0].Message, "Error: r") {
		t.Fatalf("debug logs of a rejection = %+v, want its stack", out.res.Logs)
	}
	// Without Debug, none.
	out = c.execute(compile(t, `export default () => { throw new Error("x") }`), "", relaxed(), false)
	if len(out.res.Logs) != 0 {
		t.Fatalf("logs without debug = %+v, want none", out.res.Logs)
	}
}

func TestUnitHostFloatingPromise(t *testing.T) {
	c, _ := startInProcess(t)
	for _, tc := range []struct {
		name, src string
	}{
		{"unawaited wait", `export default async (context) => { context.wait(1000); return 1 }`},
		{"unawaited wait, synchronous", `export default (context) => { context.wait(1000); return 1 }`},
		{"unawaited call", `export default async (context) => { context.echo("async", 1); return 1 }`},
		{"rejected with a wait out", `export default async (context) => { context.wait(1000); throw new Error("x") }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limitFailed(t, c.execute(compile(t, tc.src), "", relaxed(), false), sandbox.CodeFloatingPromise)
		})
	}
	for _, tc := range []struct {
		name, src string
	}{
		{"awaited", `export default async (context) => { await context.wait(5); await context.echo("async", 1); return 1 }`},
		{"settled before the return", `export default async (context) => { context.wait(1); await context.wait(200); return 1 }`},
		{"not counted", `export default async (context) => { context.echo("forget", 1); return 1 }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			succeeded(t, c.execute(compile(t, tc.src), "", relaxed(), false), `1`)
		})
	}
}

func TestUnitHostCallDepth(t *testing.T) {
	c, _ := startInProcess(t)
	// depth(n) nests n frames: itself n times below the default export.
	p := compile(t, `function depth(n) { return n <= 1 ? 1 : 1 + depth(n - 1) }
export default (context, data) => depth(data)`)
	succeeded(t, c.execute(p, "999", relaxed(), false), "999")
	failed(t, c.execute(p, "1001", relaxed(), false), sandbox.CodeScriptError, stackOverflowMessage)
	out := c.execute(p, "100000", relaxed(), true)
	failed(t, out, sandbox.CodeScriptError, stackOverflowMessage)
	if len(out.res.Logs) != 1 || !strings.Contains(out.res.Logs[0].Message, "at depth") {
		t.Fatalf("debug logs of a stack overflow = %+v, want its stack", out.res.Logs)
	}
	// The same guard in a continuation after an await.
	p = compile(t, `function depth(n) { return n <= 1 ? 1 : 1 + depth(n - 1) }
export default async (context, data) => { await context.wait(1); return depth(data) }`)
	failed(t, c.execute(p, "1001", relaxed(), false), sandbox.CodeScriptError, stackOverflowMessage)
}

func TestUnitHostNoNodeGlobals(t *testing.T) {
	c, _ := startInProcess(t)
	out := c.execute(compile(t, `export default () => [
		typeof require, typeof setTimeout, typeof setInterval, typeof process, typeof fs,
		typeof Buffer, typeof module, typeof exports, typeof console, Object.keys(globalThis).sort(),
	]`), "", relaxed(), false)
	succeeded(t, out, `["undefined","undefined","undefined","undefined","undefined","undefined",`+
		`"object","object","object",["console","exports","module"]]`)
}

func TestUnitHostContextCalls(t *testing.T) {
	c, _ := startInProcess(t)
	// Asynchronous and blocking calls carry their arguments as a JSON array
	// and return the reply's value.
	succeeded(t, c.execute(compile(t, `export default async (context) => {
		const a = await context.echo("async", 1, {b: [2]});
		const s = context.echoSync("sync", "x");
		const r = context.getRemainingExecutionTime();
		return [a, s, r > 0 && r <= 120000];
	}`), "", relaxed(), false), `[[1,{"b":[2]}],["x"],true]`)
	// A Run without a deadline has unbounded remaining time.
	lim := relaxed()
	lim.Deadline = time.Time{}
	succeeded(t, c.execute(compile(t, `export default (context) => context.getRemainingExecutionTime() === Infinity`), "", lim, false), `true`)
	// A wait is capped at the deadline, which then fails the execution.
	lim = relaxed()
	lim.Deadline = time.Now().Add(300 * time.Millisecond)
	out := c.execute(compile(t, `export default async (context) => { await context.wait(1e12); return 1 }`), "", lim, false)
	limitFailed(t, out, sandbox.CodeExecutionTimeout)
	if out.elapsed > 10*time.Second || len(out.breaches) != 1 || out.breaches[0].Kind != sandbox.BreachTime {
		t.Fatalf("capped wait: elapsed %s, breaches %+v", ms(out.elapsed), out.breaches)
	}
	// Arguments JSON cannot represent throw into the script.
	failed(t, c.execute(compile(t, `export default async (context) => context.echo("async", 1n)`), "", relaxed(), false),
		sandbox.CodeScriptError, "Do not know how to serialize a BigInt")
	failed(t, c.execute(compile(t, `export default (context) => context.echoSync("sync", 1n)`), "", relaxed(), false),
		sandbox.CodeScriptError, "Do not know how to serialize a BigInt")

	// A blocking call keeps answering asynchronous calls' replies, which
	// arrive while it waits, and ignores replies of earlier executions.
	c.manual.Store(true)
	p := compile(t, `export default async (context) => {
		const a = context.echo("async", "a");
		const s = context.echoSync("sync", "s");
		return [await a, s, await context.echo("async", "b")];
	}`)
	c.next++
	run := &sandbox.Run{ExecutionID: "manual", Hash: p.Hash, Limits: relaxed()}
	c.send(&sandbox.Load{Hash: p.Hash, JS: string(p.JS)})
	c.send(run)
	first := c.receive(time.Minute).(*sandbox.Call)
	second := c.receive(time.Minute).(*sandbox.Call)
	c.send(&sandbox.Reply{ExecutionID: "earlier", CallID: first.CallID, Value: json.RawMessage(`"stale"`)})
	c.send(&sandbox.Reply{ExecutionID: "manual", CallID: first.CallID, Value: json.RawMessage(`"A"`)})
	c.send(&sandbox.Reply{ExecutionID: "manual", CallID: second.CallID, Value: json.RawMessage(`"S"`)})
	third := c.receive(time.Minute).(*sandbox.Call)
	c.send(&sandbox.Reply{ExecutionID: "manual", CallID: third.CallID})
	res := c.receive(time.Minute).(*sandbox.Result)
	if res.ErrorCode != "" || string(res.Value) != `["A","S",null]` {
		t.Fatalf("manual calls: %s %q %s", res.ErrorCode, res.ErrorMessage, res.Value)
	}
	// A reply after the execution ended is ignored.
	c.send(&sandbox.Reply{ExecutionID: "manual", CallID: third.CallID})
	c.manual.Store(false)
	succeeded(t, c.execute(compile(t, `export default () => 1`), "", relaxed(), false), `1`)
}

func TestUnitHostBlockingCallTimesOut(t *testing.T) {
	c, _ := startInProcess(t)
	c.manual.Store(true)
	p := compile(t, `export default (context) => { try { context.echoSync("sync") } catch (e) {} ; for (;;) {} }`)
	lim := relaxed()
	lim.CallTimeout = 200 * time.Millisecond
	c.send(&sandbox.Load{Hash: p.Hash, JS: string(p.JS)})
	start := time.Now()
	c.send(&sandbox.Run{ExecutionID: "blocked", Hash: p.Hash, Limits: lim})
	if _, ok := c.receive(time.Minute).(*sandbox.Call); !ok {
		t.Fatal("no Call frame")
	}
	if b, ok := c.receive(time.Minute).(*sandbox.Breach); !ok || b.Kind != sandbox.BreachTime {
		t.Fatalf("want a time Breach, got %#v", b)
	}
	res, ok := c.receive(time.Minute).(*sandbox.Result)
	if !ok || res.ErrorCode != sandbox.CodeExecutionTimeout {
		t.Fatalf("want an execution timeout, got %#v", res)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("blocked call ended after %s", ms(elapsed))
	}
}

func TestUnitHostProtocolErrors(t *testing.T) {
	frame := func(body string) []byte {
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...) //nolint:gosec // short bodies
	}
	oversized := binary.BigEndian.AppendUint32(nil, sandbox.MaxFrame+1)
	for _, tc := range []struct {
		name string
		send func(c *conn)
		want int
	}{
		{"malformed frame", func(c *conn) { c.sendRaw(frame(`{"type":`)) }, sandbox.ExitProtocol},
		{"frame over 8 MiB", func(c *conn) { c.sendRaw(oversized) }, sandbox.ExitProtocol},
		{"unknown type", func(c *conn) { c.sendRaw(frame(`{"type":"exec"}`)) }, sandbox.ExitProtocol},
		{"helper-to-server frame", func(c *conn) { c.send(&sandbox.Result{ExecutionID: "x"}) }, sandbox.ExitProtocol},
		{"partial frame then end", func(c *conn) { c.sendRaw([]byte{0, 0}); _ = c.w.Close() }, sandbox.ExitProtocol},
		{"end of input", func(c *conn) { _ = c.w.Close() }, 0},
		{"shutdown", func(c *conn) { c.send(&sandbox.Shutdown{}) }, 0},
		{"stray reply", func(c *conn) {
			c.send(&sandbox.Reply{ExecutionID: "none", CallID: 1})
			c.send(&sandbox.Shutdown{})
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := startInProcess(t)
			tc.send(c)
			if code := c.wait(); code != tc.want {
				t.Fatalf("exit code %d, want %d", code, tc.want)
			}
		})
	}

	// Frames out of order during an execution end the helper without a
	// Result.
	wait := compile(t, `export default async (context) => { await context.wait(60000) }`)
	blocking := compile(t, `export default (context) => context.echoSync("sync")`)
	for _, tc := range []struct {
		name   string
		p      model.Program
		manual bool
		send   func(c *conn, call *sandbox.Call)
		want   int
	}{
		{"run during a run", wait, false, func(c *conn, _ *sandbox.Call) {
			c.send(&sandbox.Run{ExecutionID: "second", Hash: wait.Hash})
		}, sandbox.ExitProtocol},
		{"reply to no call", wait, false, func(c *conn, _ *sandbox.Call) {
			c.send(&sandbox.Reply{ExecutionID: "first", CallID: 99})
		}, sandbox.ExitProtocol},
		{"malformed frame", wait, false, func(c *conn, _ *sandbox.Call) { c.sendRaw(frame(`[`)) }, sandbox.ExitProtocol},
		{"end of input", wait, false, func(c *conn, _ *sandbox.Call) { _ = c.w.Close() }, 0},
		{"shutdown during a blocking call", blocking, true, func(c *conn, _ *sandbox.Call) {
			c.send(&sandbox.Shutdown{})
		}, sandbox.ExitProtocol},
		{"end during a blocking call", blocking, true, func(c *conn, _ *sandbox.Call) { _ = c.w.Close() }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := startInProcess(t)
			c.manual.Store(tc.manual)
			c.send(&sandbox.Load{Hash: tc.p.Hash, JS: string(tc.p.JS)})
			c.send(&sandbox.Run{ExecutionID: "first", Hash: tc.p.Hash, Limits: relaxed()})
			var call *sandbox.Call
			if tc.manual {
				call, _ = c.receive(time.Minute).(*sandbox.Call)
			} else {
				// Let the execution reach its await.
				time.Sleep(50 * time.Millisecond)
			}
			tc.send(c, call)
			for m := c.receive(time.Minute); m != nil; m = c.receive(time.Minute) {
				if _, ok := m.(*sandbox.Result); ok {
					t.Fatal("a Result after a protocol error")
				}
			}
			if code := c.wait(); code != tc.want {
				t.Fatalf("exit code %d, want %d", code, tc.want)
			}
		})
	}
}

func TestUnitHostResultTooLarge(t *testing.T) {
	c, _ := startInProcess(t)
	// A value too large for a frame is answered with the code the pool
	// gives any value over 100 KiB, and the helper carries on.
	out := c.execute(compile(t, `export default () => { console.log("kept"); return "x".repeat(9 << 20) }`), "", relaxed(), false)
	limitFailed(t, out, sandbox.CodePayloadTooLarge)
	if len(out.res.Value) != 0 || len(out.res.Logs) != 1 {
		t.Fatalf("oversized result kept value of %d bytes and logs %+v", len(out.res.Value), out.res.Logs)
	}
	succeeded(t, c.execute(compile(t, `export default () => 1`), "", relaxed(), false), `1`)
}

func TestUnitHostProgramCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := newProgramCache(2)
	load := func(h string) { c.load(&sandbox.Load{Hash: h, JS: "1"}) }
	load("a")
	load("b")
	if _, ok := c.get("a"); !ok { // a is now the most recently used
		t.Fatal("a missing")
	}
	load("c") // evicts b
	load("a") // cached: no compile
	if _, ok := c.get("b"); ok {
		t.Fatal("b survived eviction")
	}
	for _, h := range []string{"a", "c"} {
		if _, ok := c.get(h); !ok {
			t.Fatalf("%s evicted", h)
		}
	}
	if c.compiles != 3 {
		t.Fatalf("%d compiles, want 3", c.compiles)
	}
}

func TestUnitHostProcessCPUAdvances(t *testing.T) {
	before := processCPU()
	deadline := time.Now().Add(5 * time.Second)
	for processCPU()-before < 20*time.Millisecond && time.Now().Before(deadline) {
		for i := 0; i < 1e6; i++ {
			_ = i * i
		}
	}
	if used := processCPU() - before; used < 20*time.Millisecond {
		t.Fatalf("processCPU advanced %v over a busy loop", used)
	}
}

// A stopped alarm keeps nothing its function held, even while something
// still holds the alarm, as a stopped timer's slot in the runtime's timer
// heap can until its processor next runs its timers (#2290).
func TestUnitHostStoppedAlarmReleasesItsFunction(t *testing.T) {
	released := make(chan struct{})
	a := func() *alarm {
		held := new([1 << 20]byte)
		runtime.AddCleanup(held, func(c chan struct{}) { close(c) }, released)
		return afterFunc(time.Hour, func() { held[0]++ })
	}()
	a.stop()
	deadline := time.After(30 * time.Second)
	for {
		runtime.GC()
		select {
		case <-released:
			runtime.KeepAlive(a)
			return
		case <-deadline:
			t.Fatal("what a stopped alarm's function held is still reachable")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
