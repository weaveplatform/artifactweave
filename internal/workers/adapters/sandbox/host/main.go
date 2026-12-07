package host

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/platform/buildinfo"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// programCacheSize bounds the compiled programs a helper keeps. The pool
// (RT-03) tracks which hashes each helper holds and answers NeedProgram, so
// an evicted program costs one Load.
const programCacheSize = 64

// member adds one member to an execution's context object. RT-04's members
// and the tests' echo service are members.
type member func(x *execution, context *goja.Object) error

// options are what a helper takes besides its pipes; Main passes the
// production values and the tests their own.
type options struct {
	// members are added to every context object after wait and
	// getRemainingExecutionTime.
	members []member
	// exit ends the process when the live heap reaches its hard limit,
	// from the watchdog's goroutine while the script may still be running
	// native code: os.Exit.
	exit func(code int)
	// stderr receives the one line a helper writes before a hard exit.
	stderr io.Writer
}

// Main runs a worker-host helper over in and out until in ends, a Shutdown
// frame arrives or ctx is done, and returns the process exit code: 0, or
// sandbox.ExitProtocol after a frame it cannot accept. It exits the process
// itself, with sandbox.ExitMemory, when a script's live heap reaches its hard
// limit. It reads no configuration: each Run frame carries its limits.
func Main(ctx context.Context, in io.Reader, out io.Writer) int {
	return serve(ctx, in, out, options{exit: os.Exit, stderr: os.Stderr})
}

// inbound is one ReadFrame outcome.
type inbound struct {
	m   sandbox.Message
	err error
}

// helper is one worker-host process's state between executions: the pipes
// and the compiled programs. Nothing a script creates outlives its
// execution.
type helper struct {
	opts     options
	out      *frameWriter
	frames   chan inbound
	programs *programCache
}

func serve(ctx context.Context, in io.Reader, out io.Writer, opts options) int {
	return newHelper(out, opts).serve(ctx, in)
}

func newHelper(out io.Writer, opts options) *helper {
	return &helper{
		opts:     opts,
		out:      &frameWriter{w: out},
		frames:   make(chan inbound),
		programs: newProgramCache(programCacheSize),
	}
}

// serve sends Ready, then answers frames from in until the helper ends,
// and returns its exit code.
func (h *helper) serve(ctx context.Context, in io.Reader) int {
	if err := h.out.write(sandbox.Ready{Version: buildinfo.Version(), Pid: os.Getpid()}); err != nil {
		return sandbox.ExitProtocol
	}
	done := make(chan struct{})
	defer close(done)
	go h.read(in, done)
	for {
		var f inbound
		select {
		case <-ctx.Done():
			return 0
		case f = <-h.frames:
		}
		if f.err != nil {
			return endCode(f.err)
		}
		switch m := f.m.(type) {
		case *sandbox.Load:
			h.programs.load(m)
		case *sandbox.Run:
			if code, stop := h.run(ctx, m); stop {
				return code
			}
		case *sandbox.Reply:
			// The answer to a call of a finished execution: the server
			// answers every Call, including those the script abandoned.
		case *sandbox.Shutdown:
			return 0
		default:
			// A helper-to-server frame.
			return sandbox.ExitProtocol
		}
	}
}

// endCode is the exit code for a failed read: 0 when the server closed the
// pipe at a frame boundary, sandbox.ExitProtocol otherwise.
func endCode(err error) int {
	if errors.Is(err, io.EOF) {
		return 0
	}
	return sandbox.ExitProtocol
}

// read passes every frame of in to h.frames until a read fails or done is
// closed. One goroutine reads, so the loop can wait for a frame and a timer
// at once.
func (h *helper) read(in io.Reader, done <-chan struct{}) {
	for {
		m, err := sandbox.ReadFrame(in)
		select {
		case h.frames <- inbound{m: m, err: err}:
		case <-done:
			return
		}
		if err != nil {
			return
		}
	}
}

// run answers one Run frame: NeedProgram, or the execution's Result. stop
// reports that the helper must exit with code instead.
func (h *helper) run(ctx context.Context, m *sandbox.Run) (int, bool) {
	p, ok := h.programs.get(m.Hash)
	if !ok {
		err := h.out.write(sandbox.NeedProgram{ExecutionID: m.ExecutionID, Hash: m.Hash})
		return sandbox.ExitProtocol, err != nil
	}
	x := newExecution(h, m)
	res, code, stop := x.execute(ctx, p)
	if stop {
		return code, true
	}
	err := h.out.write(res)
	if errors.Is(err, sandbox.ErrProtocol) {
		// The value does not fit a frame. It is over RT-03's 100 KiB result
		// limit too, so the answer is the one the pool gives such a value.
		res.Value = nil
		res.ErrorCode, res.ErrorMessage = sandbox.ErrorFor(sandbox.CodePayloadTooLarge)
		err = h.out.write(res)
	}
	if err != nil {
		return sandbox.ExitProtocol, true
	}
	return 0, false
}

// frameWriter serialises the frames of the loop, the watchdog and the
// timers on one pipe.
type frameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (f *frameWriter) write(m sandbox.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sandbox.WriteFrame(f.w, m) //nolint:wrapcheck // names the frame
}

// program is one cached Load: its compiled program, or the reason goja
// refused it, which every Run of it reports as a script error.
type program struct {
	hash string
	prog *goja.Program
	err  error
}

// programCache is a least-recently-used cache of compiled programs by hash.
// Only the loop goroutine uses it.
type programCache struct {
	size  int
	order *list.List // front is the most recently used
	items map[string]*list.Element
	// compiles counts goja.Compile calls, so a test can tell a cached
	// program from a recompiled one.
	compiles int
}

func newProgramCache(size int) *programCache {
	return &programCache{size: size, order: list.New(), items: map[string]*list.Element{}}
}

// load compiles m unless its hash is cached already; the hash names the
// source, so the same hash is the same program.
func (c *programCache) load(m *sandbox.Load) {
	if el, ok := c.items[m.Hash]; ok {
		c.order.MoveToFront(el)
		return
	}
	c.compiles++
	prog, err := goja.Compile("worker.js", m.JS, true)
	if err != nil {
		err = fmt.Errorf("compile worker program: %w", err)
	}
	c.items[m.Hash] = c.order.PushFront(&program{hash: m.Hash, prog: prog, err: err})
	if c.order.Len() > c.size {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*program).hash)
	}
}

func (c *programCache) get(hash string) (*program, bool) {
	el, ok := c.items[hash]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*program), true
}
