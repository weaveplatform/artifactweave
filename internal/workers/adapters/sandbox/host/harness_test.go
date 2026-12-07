package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// childEnv makes the test binary a worker-host helper: TestMain serves the
// protocol on its standard input and output instead of running tests. The
// limit tests run there, so a CPU or memory measurement is the helper's own
// and never the test runner's.
const childEnv = "ARTIFACTWEAVE_TEST_WORKER_HOST"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(serve(context.Background(), os.Stdin, os.Stdout, testOptions(os.Stderr, os.Exit)))
	}
	os.Exit(m.Run())
}

// testOptions adds the test-only echo service to the production options.
func testOptions(stderr io.Writer, exit func(int)) options {
	return options{members: []member{echoMember}, exit: exit, stderr: stderr}
}

// echoMember adds context.echo, an asynchronous Call to the test's echo
// service, and context.echoSync, a blocking one. The test's server side
// answers service "echo" with the call's arguments.
func echoMember(x *execution, c *goja.Object) error {
	if err := c.Set("echo", func(call goja.FunctionCall) goja.Value {
		method := call.Argument(0).String()
		return x.callAsync("echo", method, call.Arguments[1:], method != "forget")
	}); err != nil {
		return err
	}
	return c.Set("echoSync", func(call goja.FunctionCall) goja.Value {
		return x.callSync("echo", call.Argument(0).String(), call.Arguments[1:])
	})
}

// conn is the server side of one helper's pipes.
type conn struct {
	t       *testing.T
	wmu     sync.Mutex
	w       io.WriteCloser
	frames  chan sandbox.Message
	readErr error
	// manual passes echo Calls to the test instead of answering them.
	manual atomic.Bool
	// services answers the Calls of the context members (token, platform,
	// axios, secrets) when set; nil passes them to the test.
	services atomic.Pointer[func(*sandbox.Call) *sandbox.Reply]
	// runContext, when set, is every Run's context, with its action and
	// debug flag.
	runContext *sandbox.RunContext
	// wait returns the helper's exit code once it has ended.
	wait   func() int
	stderr func() string
	next   int
	loads  int
	// readyFrame is the helper's first frame.
	readyFrame *sandbox.Ready
}

func newConn(t *testing.T, w io.WriteCloser, r io.Reader) *conn {
	c := &conn{t: t, w: w, frames: make(chan sandbox.Message, 256)}
	go c.read(r)
	return c
}

// read passes the helper's frames to the test, answering echo Calls on the
// way: method "fail" with an error, any other with the call's arguments.
func (c *conn) read(r io.Reader) {
	defer close(c.frames)
	for {
		m, err := sandbox.ReadFrame(r)
		if err != nil {
			c.readErr = err
			return
		}
		if call, ok := m.(*sandbox.Call); ok && call.Service == "echo" && !c.manual.Load() {
			reply := &sandbox.Reply{ExecutionID: call.ExecutionID, CallID: call.CallID, Value: call.Args}
			if call.Method == "fail" {
				reply.Value, reply.Error = nil, "echo failed"
			}
			if err := c.write(reply); err != nil {
				c.readErr = err
				return
			}
			continue
		}
		if call, ok := m.(*sandbox.Call); ok && call.Service != "echo" {
			if serve := c.services.Load(); serve != nil {
				if err := c.write((*serve)(call)); err != nil {
					c.readErr = err
					return
				}
				continue
			}
		}
		c.frames <- m
	}
}

func (c *conn) write(m sandbox.Message) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return sandbox.WriteFrame(c.w, m)
}

func (c *conn) send(m sandbox.Message) {
	c.t.Helper()
	if err := c.write(m); err != nil {
		c.t.Fatalf("send %s frame: %v", m.FrameType(), err)
	}
}

// sendRaw writes bytes that need not be a frame.
func (c *conn) sendRaw(b []byte) {
	c.t.Helper()
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := c.w.Write(b); err != nil {
		c.t.Fatalf("send raw bytes: %v", err)
	}
}

// receive returns the helper's next frame, or nil once its output ended.
func (c *conn) receive(within time.Duration) sandbox.Message {
	c.t.Helper()
	select {
	case m, ok := <-c.frames:
		if !ok {
			return nil
		}
		return m
	case <-time.After(within):
		c.t.Fatalf("no frame from the helper within %v; stderr:\n%s", within, c.stderr())
		return nil
	}
}

// ready reads the helper's Ready frame.
func (c *conn) ready() {
	c.t.Helper()
	m, ok := c.receive(30 * time.Second).(*sandbox.Ready)
	if !ok {
		c.t.Fatalf("first frame is %#v, want Ready", m)
	}
	c.readyFrame = m
}

// outcome is one execution as the server sees it.
type outcome struct {
	res      *sandbox.Result
	breaches []*sandbox.Breach
	elapsed  time.Duration
}

// execute sends Run, answers NeedProgram with Load, and reads frames up to
// the Result.
func (c *conn) execute(p model.Program, data string, lim sandbox.Limits, debug bool) outcome {
	c.t.Helper()
	c.next++
	run := &sandbox.Run{
		ExecutionID: "exec-" + strconv.Itoa(c.next),
		Hash:        p.Hash,
		Limits:      lim,
		Context:     sandbox.RunContext{Action: "GENERIC_EVENT", Debug: debug},
	}
	if c.runContext != nil {
		run.Context = *c.runContext
		run.Context.Action, run.Context.Debug = "GENERIC_EVENT", debug
	}
	if data != "" {
		run.Data = json.RawMessage(data)
	}
	start := time.Now()
	c.send(run)
	var out outcome
	for {
		switch m := c.receive(2 * time.Minute).(type) {
		case *sandbox.NeedProgram:
			if m.Hash != p.Hash || m.ExecutionID != run.ExecutionID {
				c.t.Fatalf("NeedProgram %#v for run %s of %s", m, run.ExecutionID, p.Hash)
			}
			c.loads++
			c.send(&sandbox.Load{Hash: p.Hash, JS: string(p.JS)})
			c.send(run)
		case *sandbox.Breach:
			out.breaches = append(out.breaches, m)
		case *sandbox.Result:
			if m.ExecutionID != run.ExecutionID {
				c.t.Fatalf("Result for %s, want %s", m.ExecutionID, run.ExecutionID)
			}
			out.res, out.elapsed = m, time.Since(start)
			return out
		case nil:
			c.t.Fatalf("the helper ended during %s: %v; stderr:\n%s", run.ExecutionID, c.readErr, c.stderr())
		default:
			c.t.Fatalf("unexpected %s frame during %s: %#v", m.FrameType(), run.ExecutionID, m)
		}
	}
}

// shutdown asks the helper to exit and returns its exit code.
func (c *conn) shutdown() int {
	c.t.Helper()
	c.send(&sandbox.Shutdown{})
	return c.wait()
}

// startInProcess runs a helper on this goroutine's process over pipes.
func startInProcess(t *testing.T) (*conn, *helper) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr syncBuffer
	h := newHelper(outW, testOptions(&stderr, func(code int) {
		t.Errorf("in-process helper exited with %d", code)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		code := h.serve(ctx, inR)
		_ = outW.Close()
		_ = inR.Close()
		done <- code
	}()
	c := newConn(t, inW, outR)
	var once sync.Once
	var code int
	c.wait = func() int {
		once.Do(func() {
			select {
			case code = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("the in-process helper did not end")
			}
		})
		return code
	}
	c.stderr = stderr.String
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		c.wait()
	})
	c.ready()
	return c, h
}

// startChild runs a helper in a child process: the test binary itself, made
// a helper by childEnv, as storetest's killInTransaction re-executes it.
func startChild(t *testing.T) *conn {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^$")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	// A -cover test binary that exits without finishing its tests writes
	// its counters to GOCOVERDIR, so the child's coverage of the limits
	// reaches make test's merge.
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+f.Value.String())
	}
	var stderr syncBuffer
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
		cancel()
		t.Fatal(err)
	}
	c := newConn(t, stdin, stdout)
	c.stderr = stderr.String
	var once sync.Once
	var code int
	c.wait = func() int {
		once.Do(func() {
			// Wait closes stdout, so the reader sees the end first.
			for range c.frames {
			}
			err := cmd.Wait()
			var exit *exec.ExitError
			switch {
			case err == nil:
			case errors.As(err, &exit):
				code = exit.ExitCode()
			default:
				t.Errorf("wait for the helper: %v", err)
				code = -1
			}
		})
		return code
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		c.wait()
		cancel()
	})
	c.ready()
	return c
}

// syncBuffer is a bytes.Buffer safe for a writer and a reader at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// compile transpiles a worker source the way the server does.
func compile(t *testing.T, src string) model.Program {
	t.Helper()
	p, err := sandbox.NewTranspiler(0).Compile(context.Background(), src)
	if err != nil {
		t.Fatalf("compile %q: %v", src, err)
	}
	return p
}

// defaults are JFrog's default limits (decision 0026), with the overall
// deadline from now.
func defaults() sandbox.Limits {
	return sandbox.Limits{
		CallTimeout: 5 * time.Second,
		Deadline:    time.Now().Add(20 * time.Second),
		MemoryLimit: 64 << 20,
		CPULimit:    time.Second,
	}
}

// relaxed are limits no in-process test reaches: tests in one process share
// its CPU time and heap, so only the child-process tests measure limits.
func relaxed() sandbox.Limits {
	return sandbox.Limits{
		CallTimeout: time.Minute,
		Deadline:    time.Now().Add(2 * time.Minute),
		MemoryLimit: 1 << 30,
		CPULimit:    time.Hour,
	}
}

// succeeded fails the test unless out succeeded with value.
func succeeded(t *testing.T, out outcome, value string) {
	t.Helper()
	if out.res.ErrorCode != "" || string(out.res.Value) != value {
		t.Fatalf("result = %s %q value %s, want value %s", out.res.ErrorCode, out.res.ErrorMessage, out.res.Value, value)
	}
}

// failed fails the test unless out failed with code and message.
func failed(t *testing.T, out outcome, code, message string) {
	t.Helper()
	if out.res.ErrorCode != code || out.res.ErrorMessage != message {
		t.Fatalf("result = %s %q (value %s), want %s %q", out.res.ErrorCode, out.res.ErrorMessage, out.res.Value, code, message)
	}
}

// limitFailed fails the test unless out failed with code and JFrog's
// message for it.
func limitFailed(t *testing.T, out outcome, code string) {
	t.Helper()
	_, message := sandbox.ErrorFor(code)
	failed(t, out, code, message)
}

// healthy runs a trivial execution, which must succeed on the same helper.
func healthy(t *testing.T, c *conn) {
	t.Helper()
	succeeded(t, c.execute(compile(t, "export default async () => 'ok'"), "", defaults(), false), `"ok"`)
}

func ms(d time.Duration) string { return fmt.Sprintf("%dms", d.Milliseconds()) }
