package sandbox

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

const (
	// maxContextCalls bounds service work for one execution (decision 0026).
	maxContextCalls = 8
	// readyTimeout is how long a new helper has to send Ready before it is
	// killed and counted as a start failure.
	readyTimeout = 10 * time.Second
	// breachGrace is how long a helper has to send its Result after a
	// Breach before the server kills it (decision 0026, Limits). The same
	// grace follows the execution's deadline.
	breachGrace = 100 * time.Millisecond
	// maxStartFailures consecutive failed starts fail the queued executions
	// with WORKER_KILLED and stop further starts until the next Run or
	// SetActive(true), so a helper that cannot start is not restarted in a
	// loop.
	maxStartFailures = 3
	// stderrLimit bounds what one helper's standard error adds to the
	// server log.
	stderrLimit = 64 << 10
	// shutdownGrace is how long a helper asked to shut down has to exit
	// before it is killed.
	shutdownGrace = 10 * time.Second
	// ClosingMessage is JFrog's answer to a task its worker pool refuses
	// while closing (research 17, line 327); with CodeKilled, the code is
	// [I]. The engine retries only this killed execution, by its message.
	ClosingMessage = model.MsgPoolClosing
)

// errPoolClosing ends a helper start that Close overtook.
var errPoolClosing = errors.New("worker pool is closing")

// errNotReady is a helper start that ended without a usable helper.
var errNotReady = errors.New("worker-host helper not ready")

// PoolOptions configure a Pool. A zero field takes decision 0026's
// default, the workersapi.DefaultLimits value.
type PoolOptions struct {
	// Hosts is how many helpers run executions, one each at a time.
	Hosts int
	// QueueTimeout bounds the wait for a free helper.
	QueueTimeout time.Duration
	// Timeout bounds an execution from its start on a helper.
	Timeout     time.Duration
	CallTimeout time.Duration
	MemoryLimit int64
	CPULimit    time.Duration
	// PayloadLimit bounds Data in bytes before queueing and the result's
	// value after the run.
	PayloadLimit int64
	// RecycleAfter is how many executions a helper runs before it is
	// replaced.
	RecycleAfter int
	// Executable and Args start a helper: os.Executable() and
	// "worker-host" by default. Tests point them at the test binary.
	Executable string
	Args       []string
	// Env is added to a helper's otherwise empty environment. Production
	// leaves it empty; tests set the variable that makes the test binary a
	// helper.
	Env []string
	// Log receives helper starts, failures and standard error, the last at
	// debug.
	Log *slog.Logger
}

func (o PoolOptions) withDefaults() PoolOptions {
	d := workersapi.DefaultLimits()
	if o.Hosts <= 0 {
		o.Hosts = d.Hosts
	}
	if o.QueueTimeout <= 0 {
		o.QueueTimeout = d.QueueTimeout
	}
	if o.Timeout <= 0 {
		o.Timeout = d.Timeout
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = d.CallTimeout
	}
	if o.MemoryLimit <= 0 {
		o.MemoryLimit = d.MemoryLimit
	}
	if o.CPULimit <= 0 {
		o.CPULimit = d.CPULimit
	}
	if o.PayloadLimit <= 0 {
		o.PayloadLimit = d.PayloadLimit
	}
	if o.RecycleAfter <= 0 {
		o.RecycleAfter = d.HostRecycleAfter
	}
	if o.Args == nil {
		o.Args = []string{"worker-host"}
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return o
}

// Pool runs executions on worker-host helper processes, one execution per
// helper at a time, and implements port.Sandbox. Construction does no I/O:
// helpers start on SetActive(true) or on demand.
type Pool struct {
	policy       poolConfinement
	opts         PoolOptions
	readyTimeout time.Duration
	// observe, when set by a test, sees starts, frames sent, breaches and
	// kills as they happen.
	observe func(poolEvent)

	mu             sync.Mutex
	active         bool
	closing        bool
	closed         chan struct{} // closed when Close begins
	broken         bool          // maxStartFailures in a row; no starts until reset
	failures       int
	lastStartError error
	starting       int
	busy           int
	idle           []*helperProc
	waiters        list.List // of *waiter, first in first out
	procs          map[*helperProc]struct{}
	dir            string

	// runs counts admitted Runs, which Close lets finish; bg counts the
	// pool's own goroutines (starts, calls, shutdowns).
	runs sync.WaitGroup
	bg   sync.WaitGroup
}

var _ port.Sandbox = (*Pool)(nil)

// NewPool returns a pool with opts, starting nothing.
func NewPool(opts PoolOptions) *Pool {
	return &Pool{
		opts:         opts.withDefaults(),
		readyTimeout: readyTimeout,
		closed:       make(chan struct{}),
		procs:        map[*helperProc]struct{}{},
	}
}

// poolEvent is one thing the pool did, for tests.
type poolEvent struct {
	Kind        string // "start", "send", "breach" or "kill"
	PID         int
	Frame       string
	ExecutionID string
	At          time.Time
}

func (p *Pool) trace(e poolEvent) {
	if p.observe != nil {
		e.At = time.Now()
		p.observe(e)
	}
}

// grant is a waiter's answer: a helper, or the failure that ends its wait.
type grant struct {
	h   *helperProc
	out model.RunOutput
}

type waiter struct {
	ch   chan grant // buffered: the granter never blocks
	done bool       // granted; guarded by Pool.mu
}

// failure is an execution that failed with code and JFrog's message.
func failure(code string) model.RunOutput {
	c, m := ErrorFor(code)
	return model.RunOutput{ErrorCode: c, ErrorMessage: m}
}

// closingOutput is the answer to a Run the closing pool refuses.
func closingOutput() model.RunOutput {
	return model.RunOutput{ErrorCode: CodeKilled, ErrorMessage: ClosingMessage}
}

// Run implements port.Sandbox. The payload is checked before queueing; the
// queue wait is not part of the execution's Timeout, which starts on the
// helper. No transaction is held: the caller passes none in.
func (p *Pool) Run(ctx context.Context, prog model.Program, in model.RunInput, svc port.ContextServices) (model.RunOutput, error) {
	if int64(len(in.Data)) > p.opts.PayloadLimit {
		return failure(CodePayloadTooLarge), nil
	}
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return closingOutput(), nil
	}
	// Added under the lock that Close sets closing under, so Close's Wait
	// never races an Add from zero.
	p.runs.Add(1)
	p.mu.Unlock()
	defer p.runs.Done()
	queuedAt := time.Now()
	h, out, err := p.acquire(ctx, in.QueueDeadline)
	queued := time.Since(queuedAt)
	if err != nil {
		return model.RunOutput{}, err
	}
	if h == nil {
		out.Queued = queued
		return out, nil
	}
	out, err = p.execute(ctx, h, prog, in, svc)
	out.Queued = queued
	return out, err
}

// acquire waits, first in first out, for a free helper. It returns nil and
// the failure when the wait times out, the pool closes or helpers cannot
// start. The wait ends at QueueTimeout, or at deadline when that comes
// first: the engine's wait for the worker's single-flight slot counts
// against the same queue timeout.
func (p *Pool) acquire(ctx context.Context, deadline time.Time) (*helperProc, model.RunOutput, error) {
	p.mu.Lock()
	// A new execution starts a new round of start attempts.
	p.broken, p.failures = false, 0
	for p.waiters.Len() == 0 && len(p.idle) > 0 {
		h := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		if h.isKilled() {
			continue
		}
		p.busy++
		p.mu.Unlock()
		return h, model.RunOutput{}, nil
	}
	w := &waiter{ch: make(chan grant, 1)}
	el := p.waiters.PushBack(w)
	p.fillLocked()
	p.mu.Unlock()
	wait := p.opts.QueueTimeout
	if !deadline.IsZero() {
		wait = min(wait, time.Until(deadline))
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case g := <-w.ch:
		return g.h, g.out, nil
	case <-timer.C:
		if g, ok := p.leave(el, w); ok {
			return g.h, g.out, nil
		}
		return nil, failure(CodeQueueTimeout), nil
	case <-ctx.Done():
		if g, ok := p.leave(el, w); ok && g.h != nil {
			p.release(g.h)
		}
		return nil, model.RunOutput{}, fmt.Errorf("wait for a worker-host helper: %w", context.Cause(ctx))
	}
}

// leave takes w out of the queue, or returns the grant it got meanwhile.
func (p *Pool) leave(el *list.Element, w *waiter) (grant, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w.done {
		return <-w.ch, true
	}
	p.waiters.Remove(el)
	return grant{}, false
}

// failWaitersLocked ends every queued wait with out.
func (p *Pool) failWaitersLocked(out model.RunOutput) {
	for el := p.waiters.Front(); el != nil; el = p.waiters.Front() {
		w := p.waiters.Remove(el).(*waiter)
		w.done = true
		w.ch <- grant{out: out}
	}
}

// fillLocked starts helpers up to the number wanted: Hosts while active,
// otherwise one for each running or queued execution.
func (p *Pool) fillLocked() {
	if p.closing || p.broken {
		return
	}
	want := p.opts.Hosts
	if !p.active {
		want = min(want, p.busy+p.waiters.Len())
	}
	for p.starting+p.busy+len(p.idle) < want {
		p.starting++
		p.bg.Go(p.start)
	}
}

// start starts one helper and hands it to the first waiter, or keeps it
// idle.
func (p *Pool) start() {
	h, err := p.spawn()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starting--
	if err != nil {
		if errors.Is(err, errPoolClosing) {
			return
		}
		p.failures++
		p.lastStartError = err
		p.opts.Log.Warn("worker-host helper failed to start", "error", err, "consecutive_failures", p.failures)
		if p.failures >= maxStartFailures && !p.broken {
			p.broken = true
			p.opts.Log.Error("worker-host helpers failed to start; queued executions fail with WORKER_KILLED",
				"consecutive_failures", p.failures, "error", err)
			p.failWaitersLocked(failure(CodeKilled))
		}
		p.fillLocked()
		return
	}
	if !p.broken {
		p.failures = 0
		p.lastStartError = nil
	}
	p.handOffLocked(h)
}

// spawn starts a helper process and waits for its Ready frame.
func (p *Pool) spawn() (*helperProc, error) {
	exe := p.opts.Executable
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil, fmt.Errorf("find the artifactweave executable: %w", err)
		}
	}
	p.mu.Lock()
	// Start under the lock Close sets closing under, so its snapshot contains
	// every process. No helper receives a frame until it has sent Ready.
	if p.closing {
		p.mu.Unlock()
		return nil, errPoolClosing
	}
	dir, err := p.workDirLocked()
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	stderr := &stderrLog{log: p.opts.Log}
	child, err := p.policy.launchHelper(exe, p.opts.Args, dir, p.environment(), stderr)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	h := newHelperProc(p, child.process, child.stdin)
	p.procs[h] = struct{}{}
	p.mu.Unlock()
	go h.read(child.stdout, child.diagnostics)
	timer := time.NewTimer(p.readyTimeout)
	defer timer.Stop()
	select {
	case m, ok := <-h.frames:
		if _, ready := m.(*Ready); ok && ready {
			p.trace(poolEvent{Kind: "start", PID: h.pid})
			return h, nil
		}
		h.kill()
		if !ok {
			<-h.exited
			return nil, fmt.Errorf("%w: confined worker-host %d ended before Ready with exit code %d%s", errNotReady, h.pid, h.exitCode, stderr.startupHint())
		}
		return nil, fmt.Errorf("%w: worker-host %d sent %s before Ready", errNotReady, h.pid, m.FrameType())
	case <-timer.C:
		h.kill()
		return nil, fmt.Errorf("%w: worker-host %d sent no Ready within %v", errNotReady, h.pid, p.readyTimeout)
	case <-p.closed:
		h.kill()
		return nil, errPoolClosing
	}
}

// workDirLocked returns the helpers' working directory, an empty
// temporary directory the pool creates on first use and removes on Close.
func (p *Pool) workDirLocked() (string, error) {
	if p.dir == "" {
		dir, err := p.policy.tempRoot()
		if err != nil {
			return "", fmt.Errorf("worker-host working directory: %w", err)
		}
		// The executable staging area on Windows is a sibling of work, so
		// granting the helper write access here cannot modify its image.
		if err := os.Mkdir(filepath.Join(dir, "work"), 0o700); err != nil {
			_ = os.Remove(dir)
			return "", fmt.Errorf("create worker-host scratch directory: %w", err)
		}
		p.dir = dir
	}
	return filepath.Join(p.dir, "work"), nil
}

// environment is a helper's environment: none of the server's, so no
// credential or secret the server reads from its environment reaches a
// script. Windows needs SYSTEMROOT to initialise its networking and crypto
// libraries.
func (p *Pool) environment() []string {
	env := []string{}
	if runtime.GOOS == "windows" {
		if v, ok := os.LookupEnv("SYSTEMROOT"); ok {
			env = append(env, "SYSTEMROOT="+v)
		}
	}
	return append(env, p.opts.Env...)
}

// handOffLocked gives h to the first waiter, keeps it idle, or shuts it
// down when nothing needs it.
func (p *Pool) handOffLocked(h *helperProc) {
	if h.isKilled() {
		p.fillLocked()
		return
	}
	if el := p.waiters.Front(); el != nil {
		w := p.waiters.Remove(el).(*waiter)
		w.done = true
		p.busy++
		w.ch <- grant{h: h}
		return
	}
	if p.closing || !p.active {
		p.retireLocked(h)
		return
	}
	p.idle = append(p.idle, h)
}

// release returns a helper that finished an execution: it is recycled
// after RecycleAfter executions, otherwise handed on.
func (p *Pool) release(h *helperProc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy--
	h.runs++
	if h.runs >= p.opts.RecycleAfter {
		p.retireLocked(h)
		p.fillLocked()
		return
	}
	p.handOffLocked(h)
}

// discard forgets a helper that was killed or ended during an execution and
// starts its replacement.
func (p *Pool) discard() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy--
	p.fillLocked()
}

// retireLocked asks an idle helper to exit, and kills it if it has not
// within shutdownGrace.
func (p *Pool) retireLocked(h *helperProc) {
	p.bg.Go(func() {
		if err := h.send(Shutdown{}); err != nil {
			h.kill()
		}
		_ = h.stdin.Close()
		timer := time.NewTimer(shutdownGrace)
		defer timer.Stop()
		select {
		case <-h.exited:
		case <-timer.C:
			h.kill()
		case <-p.closed:
			// Close kills and reaps every helper.
		}
	})
}

// exited removes a reaped helper. An idle one is replaced here; a busy
// one by the execution that saw it end.
func (p *Pool) exited(h *helperProc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.procs, h)
	for i, idle := range p.idle {
		if idle == h {
			p.idle = append(p.idle[:i], p.idle[i+1:]...)
			p.opts.Log.Warn("idle worker-host helper exited", "pid", h.pid, "exit_code", h.exitCode)
			p.fillLocked()
			break
		}
	}
}

// SetActive implements port.Sandbox: true starts Hosts helpers, false
// shuts the idle ones down and the busy ones once they finish.
func (p *Pool) SetActive(active bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return
	}
	p.active = active
	if active {
		p.broken, p.failures = false, 0
		p.fillLocked()
		return
	}
	for _, h := range p.idle {
		p.retireLocked(h)
	}
	p.idle = nil
}

// Ready implements port.Sandbox.
func (p *Pool) Ready(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.closing:
		return errPoolClosing
	case p.broken:
		return fmt.Errorf("worker-host helpers failed to start %d times in a row: %w", p.failures, p.lastStartError)
	}
	return nil
}

// Close stops admission: queued executions and every later Run fail with
// WORKER_KILLED and ClosingMessage. Executions already on a helper get
// until ctx ends to finish; then every helper is killed and reaped, so none
// outlives the pool. It returns once all are reaped.
func (p *Pool) Close(ctx context.Context) error {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return nil
	}
	p.closing = true
	close(p.closed)
	p.failWaitersLocked(closingOutput())
	p.idle = nil
	p.mu.Unlock()
	drained := make(chan struct{})
	go func() {
		p.runs.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-ctx.Done():
	}
	p.mu.Lock()
	procs := make([]*helperProc, 0, len(p.procs))
	for h := range p.procs {
		procs = append(procs, h)
	}
	dir := p.dir
	p.mu.Unlock()
	for _, h := range procs {
		h.kill()
	}
	for _, h := range procs {
		<-h.exited
	}
	// The executions the kill cut short end now.
	<-drained
	p.bg.Wait()
	policyErr := p.policy.close()
	if dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			return errors.Join(policyErr, fmt.Errorf("remove the worker-host working directory: %w", err))
		}
	}
	return policyErr
}

// execute runs one execution on h and returns h to the pool, or discards
// it when it was killed or ended.
func (p *Pool) execute(ctx context.Context, h *helperProc, prog model.Program, in model.RunInput,
	svc port.ContextServices,
) (model.RunOutput, error) {
	start := time.Now()
	out, keep, err := p.converse(ctx, h, prog, in, svc, start.Add(p.opts.Timeout))
	out.Ran = time.Since(start)
	if keep {
		p.release(h)
	} else {
		p.discard()
	}
	return out, err
}

// converse exchanges one execution's frames with h. keep reports that h is
// healthy and idle again.
func (p *Pool) converse(ctx context.Context, h *helperProc, prog model.Program, in model.RunInput,
	svc port.ContextServices, deadline time.Time,
) (model.RunOutput, bool, error) {
	run := Run{
		ExecutionID: in.ExecutionID,
		Hash:        prog.Hash,
		Data:        in.Data,
		Limits: Limits{
			CallTimeout: p.opts.CallTimeout, Deadline: deadline,
			MemoryLimit: p.opts.MemoryLimit, CPULimit: p.opts.CPULimit,
		},
		Context: RunContext{
			BaseURL: in.BaseURL, Action: in.Action, Debug: in.Debug, Properties: in.Properties, State: in.State,
		},
	}
	callCtx, cancelCalls := context.WithDeadline(ctx, deadline)
	defer cancelCalls()
	if !h.programs[prog.Hash] {
		if err := h.load(prog); err != nil {
			return p.lost(h, ""), false, nil
		}
	}
	if err := h.send(run); err != nil {
		if errors.Is(err, ErrProtocol) {
			// Over a frame: a payload limit configured past MaxFrame. The
			// frame was never written, so the helper is unaffected.
			return failure(CodePayloadTooLarge), true, nil
		}
		return p.lost(h, ""), false, nil
	}
	backstop := time.NewTimer(time.Until(deadline) + breachGrace)
	defer backstop.Stop()
	var grace <-chan time.Time
	var graceTimer *time.Timer
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()
	messages := helperMessages{run: &run}
	slots := make(chan struct{}, maxContextCalls)
	// One extra writer can return a refusal while every service slot is busy.
	// If the helper stops reading, bound the waiting writers as well and keep
	// watching the execution deadline and cancellation until the pipe drains.
	replied := make(chan struct{}, maxContextCalls+1)
	pendingReplies := 0
	for {
		frames := h.frames
		if pendingReplies == cap(replied) {
			frames = nil
		}
		select {
		case <-replied:
			pendingReplies--
		case m, ok := <-frames:
			if !ok {
				return p.lost(h, messages.breach), false, nil
			}
			if !messages.accept(m) {
				return p.fault(h, m), false, nil
			}
			switch m := m.(type) {
			case *NeedProgram:
				if h.load(prog) != nil || h.send(run) != nil {
					return p.lost(h, messages.breach), false, nil
				}
			case *Call:
				pendingReplies++
				p.answer(callCtx, h, svc, m, slots, replied)
			case *Breach:
				// Trace before starting the timer so observers see the full grace.
				p.trace(poolEvent{Kind: "breach", PID: h.pid, ExecutionID: run.ExecutionID})
				graceTimer = time.NewTimer(breachGrace)
				grace = graceTimer.C
			case *Result:
				return p.result(m), true, nil
			}
		case <-grace:
			// The interrupt did not land: the script is stuck where goja
			// cannot stop it.
			p.opts.Log.Warn("worker-host helper sent no result after a breach; killing it",
				"pid", h.pid, "execution_id", run.ExecutionID, "kind", messages.breach)
			h.kill()
			return failure(Breach{Kind: messages.breach}.Code()), false, nil
		case <-backstop.C:
			p.opts.Log.Warn("worker-host helper sent no result by the deadline; killing it",
				"pid", h.pid, "execution_id", run.ExecutionID)
			h.kill()
			return failure(CodeExecutionTimeout), false, nil
		case <-ctx.Done():
			h.kill()
			return model.RunOutput{}, false, fmt.Errorf("run worker execution %s: %w", run.ExecutionID, context.Cause(ctx))
		}
	}
}

// lost fails an execution whose helper ended or whose pipe broke: exit code
// ExitMemory is the hard memory limit, anything else WORKER_KILLED.
func (p *Pool) lost(h *helperProc, kind string) model.RunOutput {
	// A broken pipe with the process still running is ended here.
	h.kill()
	<-h.exited
	p.opts.Log.Warn("worker-host helper ended during an execution", "pid", h.pid, "exit_code", h.exitCode,
		"breach", kind)
	if h.exitCode == ExitMemory {
		return failure(CodeMemoryLimit)
	}
	return failure(CodeKilled)
}

// fault kills a helper that sent a frame out of order.
func (p *Pool) fault(h *helperProc, m Message) model.RunOutput {
	p.opts.Log.Warn("worker-host helper sent an unexpected frame; killing it", "pid", h.pid, "frame", m.FrameType())
	h.kill()
	return failure(CodeKilled)
}

// result converts a Result, refusing a value over PayloadLimit.
func (p *Pool) result(r *Result) model.RunOutput {
	out := model.RunOutput{
		Value: r.Value, ErrorCode: r.ErrorCode, ErrorMessage: r.ErrorMessage,
		CPU: r.CPU, PeakHeap: r.PeakHeap, StagedState: r.StagedState,
	}
	if len(r.Logs) > 0 {
		out.Logs = make([]model.LogEntry, len(r.Logs))
		for i, l := range r.Logs {
			out.Logs[i] = model.LogEntry{Level: l.Level, Message: l.Message, Time: l.Time}
		}
	}
	if int64(len(r.Value)) > p.opts.PayloadLimit {
		out.Value, out.StagedState = nil, nil
		out.ErrorCode, out.ErrorMessage = ErrorFor(CodePayloadTooLarge)
	}
	return out
}

// errNoServices answers the calls of an execution run without context
// services.
var errNoServices = errors.New("no context services for this execution")

// answer reserves capacity before dispatch and releases it when the service
// returns, so a worker can use the slot as soon as it receives its reply.
func (p *Pool) answer(ctx context.Context, h *helperProc, svc port.ContextServices, c *Call,
	slots chan struct{}, replied chan<- struct{},
) {
	select {
	case slots <- struct{}{}:
		p.bg.Go(func() {
			reply := serviceReply(ctx, svc, c)
			<-slots
			if err := h.send(reply); errors.Is(err, ErrProtocol) {
				// Over MaxFrame; the frame was not written and the helper runs
				// on. RT-04 bounds the services' answers below this.
				reply.Value = nil
				reply.Error = fmt.Sprintf("the reply to %s.%s is over the %d-byte frame limit", c.Service, c.Method, MaxFrame)
				_ = h.send(reply)
			}
			replied <- struct{}{}
		})
	default:
		p.bg.Go(func() {
			reply := Reply{ExecutionID: c.ExecutionID, CallID: c.CallID, Error: runctx.MsgForgetBusy}
			_ = h.send(reply)
			replied <- struct{}{}
		})
	}
}

func serviceReply(ctx context.Context, svc port.ContextServices, c *Call) Reply {
	reply := Reply{ExecutionID: c.ExecutionID, CallID: c.CallID}
	err := ctx.Err()
	switch {
	case err != nil:
	case svc == nil:
		err = errNoServices
	default:
		reply.Value, err = svc.Call(ctx, c.Service, c.Method, c.Args)
		if err == nil {
			// A service that returns late still answers past the deadline with an error.
			err = ctx.Err()
		}
	}
	if err != nil {
		reply.Value = nil
		reply.Error = err.Error()
	}
	return reply
}

// helperProc is one worker-host process.
type helperProc struct {
	pool   *Pool
	proc   *os.Process
	pid    int
	stdin  io.WriteCloser
	wmu    sync.Mutex
	frames chan Message
	// idle gates the reader between Ready, NeedProgram or Result and the
	// next Run, including while the pool hands the process to its next caller.
	idle atomic.Bool
	// killed is closed by the first kill; frames read after it are
	// dropped.
	killed   chan struct{}
	killOnce sync.Once
	// exited is closed once the process has been reaped; exitCode is
	// valid then.
	exited   chan struct{}
	exitCode int
	// programs are the hashes the helper holds and runs counts its
	// executions; only the execution holding the helper uses them.
	programs map[string]bool
	runs     int
}

func newHelperProc(p *Pool, proc *os.Process, stdin io.WriteCloser) *helperProc {
	return &helperProc{
		pool: p, proc: proc, pid: proc.Pid, stdin: stdin,
		frames: make(chan Message), killed: make(chan struct{}), exited: make(chan struct{}),
		programs: map[string]bool{},
	}
}

// read passes the helper's frames on until its output ends, then reaps
// the process. A frame it cannot decode kills the helper.
func (h *helperProc) read(stdout *os.File, diagnostics <-chan struct{}) {
	defer close(h.exited)
	for {
		m, err := ReadFrame(stdout)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				h.kill()
			}
			break
		}
		if h.idle.Load() {
			h.pool.fault(h, m)
			break
		}
		switch m.(type) {
		case *Ready, *Result, *NeedProgram:
			// Mark the boundary before handing off the frame: its
			// recipient may immediately send the next Run or retry.
			h.idle.Store(true)
		}
		select {
		case h.frames <- m:
		case <-h.killed:
		}
	}
	close(h.frames)
	_ = stdout.Close()
	state, err := h.proc.Wait()
	_ = h.stdin.Close()
	h.exitCode = -1
	if err == nil {
		h.exitCode = state.ExitCode()
	}
	<-diagnostics
	h.pool.exited(h)
}

// send writes one frame; the execution and its call goroutines share the
// pipe.
func (h *helperProc) send(m Message) error {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	r, isRun := m.(Run)
	if isRun {
		// A fast helper can respond before WriteFrame returns.
		h.idle.Store(false)
	}
	if err := WriteFrame(h.stdin, m); err != nil {
		if isRun {
			h.idle.Store(true)
		}
		return err
	}
	e := poolEvent{Kind: "send", PID: h.pid, Frame: m.FrameType()}
	if isRun {
		e.ExecutionID = r.ExecutionID
	}
	h.pool.trace(e)
	return nil
}

func (h *helperProc) isKilled() bool {
	select {
	case <-h.killed:
		return true
	default:
		return false
	}
}

// load sends prog and records that the helper holds it.
func (h *helperProc) load(prog model.Program) error {
	if err := h.send(Load{Hash: prog.Hash, JS: string(prog.JS)}); err != nil {
		return err
	}
	h.programs[prog.Hash] = true
	return nil
}

// kill ends the process; the reader reaps it.
func (h *helperProc) kill() {
	h.killOnce.Do(func() {
		close(h.killed)
		h.pool.trace(poolEvent{Kind: "kill", PID: h.pid})
		// An error means the process has already exited.
		_ = h.proc.Kill()
	})
}

// stderrLog copies a helper's standard error to the server log at debug,
// line by line, up to stderrLimit bytes.
type stderrLog struct {
	log       *slog.Logger
	mu        sync.Mutex
	pid       int
	n         int
	line      []byte
	firstLine string
}

func (s *stderrLog) setPID(pid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pid = pid
}

func (s *stderrLog) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n >= stderrLimit {
		return len(b), nil
	}
	take := b[:min(len(b), stderrLimit-s.n)]
	s.n += len(take)
	for _, c := range take {
		if c == '\n' {
			s.emitLocked()
			continue
		}
		s.line = append(s.line, c)
	}
	if s.n >= stderrLimit {
		s.emitLocked()
		s.log.Debug("worker-host standard error truncated", "pid", s.pid, "limit_bytes", stderrLimit)
	}
	return len(b), nil
}

func (s *stderrLog) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitLocked()
}

func (s *stderrLog) emitLocked() {
	if len(s.line) > 0 {
		if s.firstLine == "" {
			s.firstLine = string(s.line[:min(len(s.line), 1024)])
		}
		s.log.Debug("worker-host standard error", "pid", s.pid, "line", string(s.line))
		s.line = s.line[:0]
	}
}

func (s *stderrLog) startupHint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.firstLine == "" {
		return ""
	}
	return ": " + s.firstLine
}
