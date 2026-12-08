package host

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// maxStackFrames is the JavaScript call depth past which goja throws its
// stack overflow, so runaway recursion fails as a script error before it
// exhausts memory. It is internal: JFrog's maxCallDepth (default 5) is the
// depth of nested worker executions, which EXE-01 enforces on the call chain.
const maxStackFrames = 1000

// stackOverflowMessage is the errorMessage of a script that exceeds
// maxStackFrames. goja's StackOverflowError carries only a stack; JFrog's
// Node runtime reports V8's RangeError text, which this reuses [I].
const stackOverflowMessage = "Maximum call stack size exceeded"

// notFunctionMessage fails an execution whose default export is not a
// function: RT-01 refuses a source without a default export, not one whose
// default export is a value.
const notFunctionMessage = "the worker's default export is not a function"

var (
	// errStopped is the interrupt value of an execution the helper stops
	// without a Result: a protocol error, a closed pipe or a done context.
	errStopped = errors.New("execution stopped")
	// errNotFunction reports a default export that is not a function.
	errNotFunction = errors.New(notFunctionMessage)
)

// failure is a failed execution's error code and message.
type failure struct {
	code    string
	message string
}

// limitFailure is the failure of a limit's code with JFrog's message.
func limitFailure(code string) *failure {
	c, m := sandbox.ErrorFor(code)
	return &failure{code: c, message: m}
}

// execution is one Run on its own goja runtime. The loop goroutine, which
// runs execute, owns the runtime: every other goroutine (the watchdog, the
// timers and the settle functions) reaches it only through vm.Interrupt or
// the job queue.
type execution struct {
	h        *helper
	run      *sandbox.Run
	vm       *goja.Runtime
	deadline time.Time // monotonic; zero for none

	// Captured before the program runs, so a script that replaces JSON,
	// Promise or Error cannot change how its data, result and errors are
	// converted.
	parse, stringify, resolve goja.Callable
	promiseCtor, errorCtor    goja.Value

	logs logBook
	// staged is the worker state the script leaves, returned as
	// Result.StagedState: the Run's state, changed by context.state.
	staged map[string]string
	// token is the platformToken once the server issued it.
	token goja.Value

	// pending counts the counted host operations the script started that
	// have not settled; non-zero when its promise settles is a floating
	// promise.
	pending  int
	calls    map[uint64]func(*sandbox.Reply)
	nextCall uint64
	timers   []*alarm

	// mu guards the fields below, which other goroutines set.
	mu       sync.Mutex
	queue    []func() error
	kind     string // the first limit breached, a sandbox.Breach kind
	stopped  bool
	code     int // the exit code when stopped
	finished bool
	ready    chan struct{} // a job is queued
	wake     chan struct{} // closed on the first breach or stop
}

func newExecution(h *helper, run *sandbox.Run) *execution {
	x := &execution{
		h:     h,
		run:   run,
		calls: map[uint64]func(*sandbox.Reply){},
		ready: make(chan struct{}, 1),
		wake:  make(chan struct{}),
	}
	if !run.Limits.Deadline.IsZero() {
		// The frame's time has no monotonic reading; this one does, so a
		// wall-clock step cannot move the deadline.
		x.deadline = time.Now().Add(time.Until(run.Limits.Deadline))
	}
	return x
}

// execute runs the program and returns the execution's Result, or stop with
// the exit code when the helper must end without one.
func (x *execution) execute(ctx context.Context, p *program) (sandbox.Result, int, bool) {
	res := sandbox.Result{ExecutionID: x.run.ExecutionID}
	if p.err != nil {
		res.ErrorCode, res.ErrorMessage = sandbox.CodeScriptError, p.err.Error()
		return res, 0, false
	}
	if err := x.newRuntime(); err != nil {
		res.ErrorCode, res.ErrorMessage = sandbox.CodeScriptError, err.Error()
		return res, 0, false
	}
	w := startWatchdog(x)
	var deadline *alarm
	if !x.deadline.IsZero() {
		deadline = afterFunc(time.Until(x.deadline), func() { x.breach(sandbox.BreachTime) })
	}
	value, fail := x.settle(ctx, p.prog)
	if deadline != nil {
		deadline.stop()
	}
	for _, t := range x.timers {
		t.stop()
	}
	// The final check runs while the runtime still holds what the script
	// retained, so a script that allocates and returns between two samples
	// is still measured.
	use := w.stop()
	x.mu.Lock()
	x.finished = true
	kind, stopped, code := x.kind, x.stopped, x.code
	x.mu.Unlock()
	if stopped {
		return res, code, true
	}
	res.CPU, res.PeakHeap = use.cpu, use.peak
	res.Logs, res.StagedState = x.logs.entries, x.staged
	switch {
	case kind != "":
		f := limitFailure(sandbox.Breach{Kind: kind}.Code())
		res.ErrorCode, res.ErrorMessage = f.code, f.message
	case fail != nil:
		res.ErrorCode, res.ErrorMessage = fail.code, fail.message
	default:
		res.Value = value
	}
	return res, 0, false
}

// newRuntime creates the execution's runtime: goja's built-ins, module,
// exports and console, and nothing else. require, setTimeout, process and
// the rest of Node stay undefined.
func (x *execution) newRuntime() error {
	vm := goja.New()
	vm.SetMaxCallStackSize(maxStackFrames)
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	x.vm = vm
	jsonObj := vm.Get("JSON").ToObject(vm)
	x.parse, _ = goja.AssertFunction(jsonObj.Get("parse"))
	x.stringify, _ = goja.AssertFunction(jsonObj.Get("stringify"))
	x.promiseCtor = vm.Get("Promise")
	x.resolve, _ = goja.AssertFunction(x.promiseCtor.ToObject(vm).Get("resolve"))
	x.errorCtor = vm.Get("Error")
	module := vm.NewObject()
	exports := vm.NewObject()
	if err := module.Set("exports", exports); err != nil {
		return err //nolint:wrapcheck // goja's text is the script error
	}
	for name, v := range map[string]any{"module": module, "exports": exports, "console": x.newConsole()} {
		if err := vm.Set(name, v); err != nil {
			return err //nolint:wrapcheck // goja's text is the script error
		}
	}
	return nil
}

// settle runs the program, calls its default export with (context, data)
// and runs the loop until the promise it returns settles. It returns the
// result as JSON, or the failure; a breach or stop recorded on x overrides
// either.
func (x *execution) settle(ctx context.Context, prog *goja.Program) (json.RawMessage, *failure) {
	var promise *goja.Promise
	err := x.enter(func() error {
		fn, err := x.defaultExport(prog)
		if err != nil {
			return err
		}
		cobj, err := x.newContext()
		if err != nil {
			return err
		}
		data := goja.Undefined()
		if len(x.run.Data) > 0 {
			if data, err = x.parse(goja.Undefined(), x.vm.ToValue(string(x.run.Data))); err != nil {
				return err
			}
		}
		ret, err := fn(goja.Undefined(), cobj, data)
		if err != nil {
			return err
		}
		// Promise.resolve awaits a thenable as await would and wraps any
		// other value in a fulfilled promise, so one path handles both.
		p, err := x.resolve(x.promiseCtor, ret)
		if err != nil {
			return err
		}
		promise = asPromise(p)
		return nil
	})
	if err != nil {
		return nil, x.failure(err)
	}
	for promise.State() == goja.PromiseStatePending {
		if x.ended() {
			return nil, nil
		}
		select {
		case <-x.wake:
		case <-x.ready:
			if err := x.runJobs(); err != nil {
				return nil, x.failure(err)
			}
		case f := <-x.h.frames:
			x.dispatch(f, 0)
		case <-ctx.Done():
			x.stop(0)
		}
	}
	if x.ended() {
		return nil, nil
	}
	if x.pending > 0 {
		return nil, limitFailure(sandbox.CodeFloatingPromise)
	}
	if promise.State() == goja.PromiseStateRejected {
		return nil, x.thrown(promise.Result(), nil)
	}
	var value json.RawMessage
	err = x.enter(func() error {
		var err error
		value, err = x.toJSON(promise.Result())
		return err
	})
	if err != nil {
		return nil, x.failure(err)
	}
	return value, nil
}

// defaultExport runs the program and returns its default export.
func (x *execution) defaultExport(prog *goja.Program) (goja.Callable, error) {
	exports, err := x.vm.RunProgram(prog)
	if err != nil {
		return nil, err //nolint:wrapcheck // classified by failure
	}
	obj, ok := exports.(*goja.Object)
	if !ok {
		return nil, errNotFunction
	}
	fn, ok := goja.AssertFunction(obj.Get("default"))
	if !ok {
		return nil, errNotFunction
	}
	return fn, nil
}

// asPromise returns the promise v holds; v is the result of the captured
// Promise.resolve, which is always one.
func asPromise(v goja.Value) *goja.Promise {
	if obj, ok := v.(*goja.Object); ok && obj.ExportType() == reflect.TypeFor[*goja.Promise]() {
		if p, ok := obj.Export().(*goja.Promise); ok {
			return p
		}
	}
	// Unreachable while x.resolve is the built-in Promise.resolve.
	panic("Promise.resolve returned a non-promise")
}

// toJSON converts a settled value to the Result's JSON; undefined, and any
// value JSON.stringify leaves undefined, is no value.
func (x *execution) toJSON(v goja.Value) (json.RawMessage, error) {
	if goja.IsUndefined(v) {
		return nil, nil
	}
	s, err := x.stringify(goja.Undefined(), v)
	if err != nil {
		return nil, err //nolint:wrapcheck // classified by failure
	}
	if goja.IsUndefined(s) {
		return nil, nil
	}
	return json.RawMessage(s.String()), nil
}

// enter runs f, a contiguous run of JavaScript on the loop, under the call
// timeout: a timer interrupts it when it runs longer. JFrog defines
// callTimeMillis only as "call time"; limiting each run between awaits is
// this reading of it [I].
func (x *execution) enter(f func() error) error {
	if d := x.run.Limits.CallTimeout; d > 0 {
		t := afterFunc(d, func() { x.breach(sandbox.BreachTime) })
		defer t.stop()
	}
	return f()
}

// alarm is a time.AfterFunc whose function is dropped when it stops. A
// stopped timer can stay in the runtime's timer heap of the processor that
// started it, function and all, until that processor next runs its timers;
// an idle one may not for seconds. Every timer of an execution holds the
// execution, and through it the runtime and all the script retained, so a
// stopped timer would carry that into the next execution's heap baseline,
// which would then miss a script retaining as much again (#2290). Stopped,
// an alarm holds only itself.
type alarm struct {
	t  *time.Timer
	mu sync.Mutex
	f  func()
}

// afterFunc calls f in its own goroutine after d, unless the alarm stops
// first.
func afterFunc(d time.Duration, f func()) *alarm {
	a := &alarm{f: f}
	a.t = time.AfterFunc(d, a.fire)
	return a
}

func (a *alarm) fire() {
	a.mu.Lock()
	f := a.f
	a.mu.Unlock()
	if f != nil {
		f()
	}
}

// stop stops the timer and drops f; f may already be running.
func (a *alarm) stop() {
	a.t.Stop()
	a.mu.Lock()
	a.f = nil
	a.mu.Unlock()
}

// failure classifies an error from the runtime. A breach or stop is read
// from x by execute, so it returns nil for an interrupt.
func (x *execution) failure(err error) *failure {
	var interrupted *goja.InterruptedError
	var overflow *goja.StackOverflowError
	var exc *goja.Exception
	switch {
	case errors.As(err, &interrupted):
		return nil
	case errors.As(err, &overflow):
		return x.scriptFailure(stackOverflowMessage, stackOverflowMessage+"\n"+overflow.String())
	case errors.As(err, &exc):
		return x.thrown(exc.Value(), exc)
	}
	return x.scriptFailure(err.Error(), "")
}

// thrown is the failure of a thrown or rejected value v: an Error's message
// or the value as a string, and as its stack the exception's trace when the
// value was thrown, else the Error's stack property. Reading them may run
// the script's own getters or toString, so it runs as a call into the
// runtime, under the call timeout.
func (x *execution) thrown(v goja.Value, exc *goja.Exception) *failure {
	msg, stack := "uncaught exception", ""
	if v == nil {
		v = goja.Undefined()
	}
	err := x.enter(func() error {
		return x.guard(func() {
			obj, ok := v.(*goja.Object)
			if !ok || obj.ClassName() != "Error" {
				msg = v.String()
			} else {
				msg = obj.Get("message").String()
				if s := obj.Get("stack"); s != nil && !goja.IsUndefined(s) {
					stack = s.String()
				}
			}
			if exc != nil {
				stack = exc.String()
			}
		})
	})
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		return nil
	}
	return x.scriptFailure(msg, stack)
}

// scriptFailure is a WORKER_SCRIPT_ERROR with msg. With Debug set, the
// JavaScript stack goes to the logs.
func (x *execution) scriptFailure(msg, stack string) *failure {
	if x.run.Context.Debug && stack != "" {
		x.logs.add("error", stack)
	}
	return &failure{code: sandbox.CodeScriptError, message: msg}
}

// guard runs f as a native function called from Go, so goja turns what it
// throws into the returned error instead of a panic: a JavaScript exception,
// an interrupt or a stack overflow.
func (x *execution) guard(f func()) error {
	fn, _ := goja.AssertFunction(x.vm.ToValue(func(goja.FunctionCall) goja.Value {
		f()
		return goja.Undefined()
	}))
	_, err := fn(goja.Undefined())
	return err //nolint:wrapcheck // classified by the caller
}

// ended reports a breach or stop.
func (x *execution) ended() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.kind != "" || x.stopped
}

// breach records the first limit an execution breaks, interrupts the
// script and tells the server with a Breach frame, which RT-03 uses to kill
// a helper whose interrupt does not land. Later breaches, and any after the
// execution finished, are ignored, so a Breach never follows its Result.
func (x *execution) breach(kind string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.kind != "" || x.stopped || x.finished {
		return
	}
	x.kind = kind
	x.vm.Interrupt(kind)
	// A failed write means the server closed the pipe; the next read ends
	// the helper.
	_ = x.h.out.write(sandbox.Breach{ExecutionID: x.run.ExecutionID, Kind: kind})
	close(x.wake)
}

// limit records a breach that the final check finds after the script
// stopped: no interrupt is needed and no Breach frame is sent.
func (x *execution) limit(kind string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.kind == "" {
		x.kind = kind
	}
}

// stop ends the execution without a Result; the helper exits with code.
func (x *execution) stop(code int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stopped {
		return
	}
	x.stopped, x.code = true, code
	x.vm.Interrupt(errStopped)
	if x.kind == "" {
		close(x.wake)
	}
}

// post queues job to run on the loop; any goroutine may call it.
func (x *execution) post(job func() error) {
	x.mu.Lock()
	x.queue = append(x.queue, job)
	x.mu.Unlock()
	select {
	case x.ready <- struct{}{}:
	default:
	}
}

// runJobs runs the queued jobs on the loop, each under the call timeout.
func (x *execution) runJobs() error {
	x.mu.Lock()
	jobs := x.queue
	x.queue = nil
	x.mu.Unlock()
	for _, job := range jobs {
		if err := x.enter(job); err != nil {
			return err
		}
	}
	return nil
}

// dispatch handles a frame read while the execution runs. It returns the
// Reply that answers blocking, the call a blocking context member waits for
// (0 for none); it queues the settling of an asynchronous call's promise,
// and ends the helper on anything other than a Reply.
func (x *execution) dispatch(f inbound, blocking uint64) *sandbox.Reply {
	if f.err != nil {
		x.stop(endCode(f.err))
		return nil
	}
	r, ok := f.m.(*sandbox.Reply)
	if !ok {
		x.stop(sandbox.ExitProtocol)
		return nil
	}
	if r.ExecutionID != x.run.ExecutionID {
		// An answer to a call of an earlier execution.
		return nil
	}
	if blocking != 0 && r.CallID == blocking {
		return r
	}
	waiter, ok := x.calls[r.CallID]
	if !ok {
		x.stop(sandbox.ExitProtocol)
		return nil
	}
	delete(x.calls, r.CallID)
	waiter(r)
	return nil
}
