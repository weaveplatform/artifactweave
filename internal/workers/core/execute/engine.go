package execute

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// The engine's sentinels. A trigger tells them apart with errors.Is.
var (
	// ErrNotRunnable: the worker is disabled; only a test run runs it.
	ErrNotRunnable = errors.New("worker is disabled")
	// ErrBlocked: repeated failures have blocked the worker; only a test
	// run runs it until the block ends.
	ErrBlocked = errors.New("worker is blocked after repeated failures")
	// ErrRetry wraps the error Run returns, beside the recorded outcome,
	// when running again may succeed: a store failure, WORKER_QUEUE_TIMEOUT
	// and a WORKER_KILLED caused by the pool closing. A queued trigger
	// retries only these; every other failure is final.
	ErrRetry = errors.New("worker execution may be retried")
)

// SchedulerPrincipal is the triggeredBy of a scheduled run.
const SchedulerPrincipal = "scheduler"

// Session is one execution's context services, closed when it ends:
// runctx.Services in production.
type Session interface {
	port.ContextServices
	Close(ctx context.Context) error
}

// Deps are the engine's collaborators.
type Deps struct {
	Meters   metric.MeterProvider
	Store    port.Store
	Compiler port.Compiler
	Sandbox  port.Sandbox
	// Services builds one execution's context services; internal/app's
	// module passes runctx.Runtime.Services.
	Services func(runctx.Execution) Session
	// Reach tells whether a project worker reaches an event's repository
	// (definitions.Reach, #2331); nil reaches none, so a project worker
	// runs for no repository's event.
	Reach definitions.Reacher
	// BaseURL is context.baseUrl.
	BaseURL string
	// Limits are the workers.* settings; workersapi.DefaultLimits when
	// zero.
	Limits workersapi.Limits
	// Log is artifactweave.workers: blocks and chain skips at WARN, a
	// debug worker's console lines at DEBUG.
	Log *slog.Logger
	// Now is the clock of the back-off, the block and the record;
	// time.Now when nil. Waits use real time.
	Now func() time.Time
}

// RunOptions are what a trigger adds to a run.
type RunOptions struct {
	// TriggeredBy is the principal or token subject whose operation raised
	// the run, or SchedulerPrincipal; a test of unsaved code runs as it.
	TriggeredBy string
	// TestRun marks a run without side effects: a disabled or blocked
	// worker runs, platformHttp only reads, and no state or failure count
	// changes (baseline rule 13).
	TestRun bool
	// Unsaved distinguishes a test of a named program before its first
	// deploy from one using the definition stored under the same key.
	Unsaved bool
	// ForceRecord records the run whatever its outcome and the worker's
	// debug, as a keyed test sent with debug=true is (EXE-02). The history
	// must still be enabled.
	ForceRecord bool
	// StagedSecrets and StagedProperties are a test request's, applied in
	// order over the saved ones.
	StagedSecrets    []definitions.Entry
	StagedProperties []definitions.Entry
	// ChainKey is a test's chainKey, which runs.Service has checked: the
	// Chain whose shared keys the run gets. Empty runs a saved worker with
	// the keys of the Chain it belongs to, if any.
	ChainKey string
	// Code, when set, runs instead of the saved source: a test's. It is
	// compiled for this run.
	Code string
	// KeepLogs returns the run's console lines in Outcome.Logs, redacted
	// as the record's are: a test sent with debug=true asks for them.
	KeepLogs bool
	// Target is the artifact an artifact action's event concerns; the
	// engine checks the worker's filter against it again.
	Target *Target
}

// Target is an artifact an event concerns.
type Target struct {
	RepoKey string
	Class   repo.Class
	Path    string
	// Owner is the repository's project as the event or payload recorded
	// it. It decides a project worker's reach only when no repository has
	// RepoKey: one removed since the event, whose binding and shares went
	// with it, or one a BEFORE_REPO_CREATE is about to create.
	Owner string
}

// Engine runs workers for every trigger (decision 0026): it decides
// whether a worker runs, admits one execution per worker at a time, hands
// the compiled program to the sandbox and turns the script's answer into a
// model.Outcome; it saves state, records the execution and counts
// failures. It never holds a transaction across the sandbox (baseline rule
// 13).
type Engine struct {
	d       Deps
	limits  workersapi.Limits
	flight  flight
	metrics *recorder
}

// New returns an engine over d. It does no I/O.
func New(d Deps) *Engine {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	limits := d.Limits
	defaults := workersapi.DefaultLimits()
	if reflect.ValueOf(limits).IsZero() {
		limits = defaults
	}
	if limits.MaxCallDepth <= 0 {
		limits.MaxCallDepth = defaults.MaxCallDepth
	}
	if limits.QueueTimeout <= 0 {
		limits.QueueTimeout = defaults.QueueTimeout
	}
	if limits.Timeout <= 0 {
		limits.Timeout = defaults.Timeout
	}
	if limits.HistoryMaxEntrySize <= 0 {
		limits.HistoryMaxEntrySize = defaults.HistoryMaxEntrySize
	}
	return &Engine{d: d, limits: limits, metrics: newRecorder(d.Meters)}
}

// Wants returns the enabled workers of action whose filter selects the
// artifact at itemPath in repository repoKey of class: the trigger's cheap
// pre-check, which reads no program and starts no helper ("a worker that
// does not match costs nothing", decision 0026). A worker saved under an
// alias answers for the action the alias names.
//
// It does not judge a project worker's reach: the after-action consumer
// calls it inside the event's transaction, where reading sharing would take
// the project authority guard after the work queue's locks, against the
// order access.Projects.Guard asks for. Run judges reach, outside any
// transaction, before anything runs.
func (e *Engine) Wants(
	ctx context.Context, action model.WorkerAction, repoKey string, class repo.Class, itemPath string,
) ([]model.Worker, error) {
	want := canonical(action)
	var out []model.Worker
	target := Target{RepoKey: repoKey, Class: class, Path: itemPath}
	// One indexed read per spelling (workers_action) rather than every
	// enabled worker: an event trigger calls this for each committed
	// create, so a deploy with no worker of the action costs one empty
	// read, and no source is loaded for the workers of other actions.
	for _, name := range catalogue.Spellings(want) {
		listed, err := e.d.Store.Workers().List(ctx, port.WorkerFilter{Action: model.WorkerAction(name), EnabledOnly: true})
		if err != nil {
			return nil, fmt.Errorf("list workers of %s: %w", want, err)
		}
		for _, w := range listed {
			if selects(w, &target) {
				out = append(out, w)
			}
		}
	}
	slices.SortFunc(out, func(a, b model.Worker) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// canonical is the action an alias names, the action itself otherwise.
func canonical(a model.WorkerAction) string {
	if name, ok := catalogue.Canonical(string(a)); ok {
		return name
	}
	return string(a)
}

// selects reports whether w's artifact filter admits t. An action without
// a repository filter, or a worker that sent none, admits every artifact.
func selects(w model.Worker, t *Target) bool {
	if t == nil || !w.Filter.Present {
		return true
	}
	a, ok := catalogue.Lookup(string(w.Action))
	if ok && (a.FilterType != catalogue.FilterRepo || catalogue.BuildScoped(a.Name)) {
		return true
	}
	if ok && catalogue.RepositoryScoped(a.Name) {
		return w.Filter.MatchesRepository(t.RepoKey, t.Class)
	}
	return w.Filter.Matches(t.RepoKey, t.Class, t.Path)
}

// reaches reports whether w's project reaches t's repository (#2331): a
// project worker of a repository action runs only for its project's
// repositories and those shared with it, whatever its any* switches say,
// which then mean any of the project's [I]. A platform worker, a run with
// no target and an action that concerns no repository, a build's
// included, are not limited.
func (e *Engine) reaches(ctx context.Context, w model.Worker, t *Target) (bool, error) {
	if w.ProjectKey == "" || t == nil {
		return true, nil
	}
	a, ok := catalogue.Lookup(string(w.Action))
	if !ok || a.FilterType != catalogue.FilterRepo || catalogue.BuildScoped(a.Name) {
		return true, nil
	}
	if e.d.Reach == nil {
		return false, nil
	}
	in, err := e.d.Reach.Includes(ctx, w.ProjectKey, t.RepoKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return t.Owner == w.ProjectKey, nil
	}
	if err != nil {
		return false, fmt.Errorf("repository %q: %w", t.RepoKey, err)
	}
	return in, nil
}

// execution is one admitted run.
type execution struct {
	w        model.Worker
	action   catalogue.Action
	trigger  model.WorkerTrigger
	payload  json.RawMessage
	opts     RunOptions
	chain    workersapi.Chain
	trace    string
	started  time.Time
	shared   *model.Chain
	finished bool
	// Context calls can overlap. Keep values returned before a rotation until output is rendered.
	seen sync.Map // map[string]struct{}
}

// Run runs w for trigger t with payload (decision 0026). In order:
//  1. A worker already on ctx's call chain, or one past
//     workers.max_call_depth, is not run: Proceed, no record, no failure.
//     A disabled worker is ErrNotRunnable and a blocked one ErrBlocked,
//     both unless opts.TestRun. A worker whose filter does not select
//     opts.Target is not run: Proceed. Nor is a project worker of a
//     repository action whose project does not reach opts.Target's
//     repository (reaches); a failure to tell is ErrRetry.
//  2. One execution per worker runs at a time; the wait counts against
//     workers.queue_timeout together with the sandbox's.
//  3. The program is compiled through the Compiler, whose cache holds
//     saved workers' programs by hash.
//  4. The sandbox runs it with the worker's state, properties and context
//     services; no transaction is held.
//  5. The answer is normalised (normalise); on success the state the
//     script left replaces the saved state, unless it breaks the limits or
//     this is a test run.
//  6. The execution is recorded when the history is enabled: a failure
//     always, a success when the worker is debug or opts.ForceRecord; a
//     test run only with opts.ForceRecord.
//  7. A failure counts towards the back-off, except WORKER_QUEUE_TIMEOUT,
//     a pool closing and test runs.
//
// A failed execution is an Outcome with ErrorCode set and Decision
// Proceed: a failing before-action never refuses its operation. The error
// is nil then, unless the failure may be retried (ErrRetry) or ctx ended.
func (e *Engine) Run(
	ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage, opts RunOptions,
) (model.Outcome, error) {
	proceed := model.Outcome{Decision: model.Proceed}
	chain := workersapi.ChainFrom(ctx)
	if w.Key != "" && chain.Contains(w.Key) {
		e.metrics.skip(ctx, w.Action, "chain")
		// The nested request comes from this worker's own execution, which
		// holds its slot: waiting for it would only end in a queue timeout.
		e.d.Log.DebugContext(ctx, "worker already on the call chain is not run",
			"worker", w.Key, "chain", strings.Join(chain, ">"))
		return proceed, nil
	}
	if len(chain) >= e.limits.MaxCallDepth {
		e.metrics.skip(ctx, w.Action, "depth")
		e.d.Log.WarnContext(ctx, "worker call depth reached; worker not run",
			"worker", w.Key, "chain", strings.Join(chain, ">"), "max_call_depth", e.limits.MaxCallDepth)
		return proceed, nil
	}
	if !opts.TestRun {
		if !w.Enabled {
			e.metrics.skip(ctx, w.Action, "disabled")
			return proceed, fmt.Errorf("worker %s: %w", w.Key, ErrNotRunnable)
		}
		if w.Blocked(e.d.Now()) {
			e.metrics.skip(ctx, w.Action, "blocked")
			return proceed, fmt.Errorf("worker %s until %s: %w", w.Key, w.BlockedUntil.UTC().Format(time.RFC3339), ErrBlocked)
		}
	}
	if !selects(w, opts.Target) {
		e.metrics.skip(ctx, w.Action, "filter")
		return proceed, nil
	}
	if ok, err := e.reaches(ctx, w, opts.Target); err != nil {
		return proceed, fmt.Errorf("%w: worker %s project reach: %w", ErrRetry, w.Key, err)
	} else if !ok {
		e.metrics.skip(ctx, w.Action, "project")
		return proceed, nil
	}
	action, _ := catalogue.Lookup(string(w.Action))
	if action.Name == "" {
		action.Name = string(w.Action)
	}
	x := &execution{
		w: w, action: action, trigger: t, payload: payload, opts: opts, chain: chain,
		trace: newTraceID(), started: e.d.Now(),
	}
	if e.metrics == nil {
		return e.run(ctx, x)
	}
	e.metrics.begin(ctx, x)
	defer e.metrics.end(ctx, x)
	out, err := e.run(ctx, x)
	// Some finished runs also return ErrRetry, notably a queue timeout.
	if err != nil && !x.finished {
		e.metrics.count(ctx, x, "internal_error")
	}
	return out, err
}

// run admits x and runs it.
func (e *Engine) run(ctx context.Context, x *execution) (model.Outcome, error) {
	deadline := time.Now().Add(e.limits.QueueTimeout)
	if x.w.Key != "" {
		release, err := e.flight.acquire(ctx, x.w.Key, deadline)
		if errors.Is(err, errSlotTimeout) {
			return e.finish(ctx, x, failure(model.CodeQueueTimeout), nil)
		}
		if err != nil {
			return model.Outcome{Decision: model.Proceed}, err
		}
		defer release()
	}
	program, failed, err := e.compile(ctx, x)
	if err != nil {
		return model.Outcome{Decision: model.Proceed}, err
	}
	if failed != nil {
		return e.finish(ctx, x, *failed, nil)
	}
	state, err := e.state(ctx, x)
	if err != nil {
		return model.Outcome{Decision: model.Proceed, TraceID: x.trace, Ran: true},
			fmt.Errorf("%w: read worker %s state: %w", ErrRetry, x.w.Key, err)
	}
	shared, err := e.sharedChain(ctx, x)
	if err != nil {
		return model.Outcome{Decision: model.Proceed, TraceID: x.trace, Ran: true},
			fmt.Errorf("%w: read worker %s chain: %w", ErrRetry, x.w.Key, err)
	}
	x.shared = &shared
	props := properties(x.w.Properties, x.opts.StagedProperties)
	for k, v := range shared.Properties {
		// The worker's own key wins over the Chain's.
		if _, own := props[k]; !own {
			props[k] = v
		}
	}
	svc := e.d.Services(runctx.Execution{
		Worker: x.w, Caller: x.opts.TriggeredBy, Test: x.opts.TestRun,
		Deadline: deadline.Add(e.limits.Timeout), Chain: x.chain, StagedSecrets: x.opts.StagedSecrets,
		SharedChain: shared.Key, Protect: func(v string) { x.seen.Store(v, struct{}{}) },
	})
	out, err := e.d.Sandbox.Run(ctx, program, model.RunInput{
		ExecutionID: x.trace, Data: x.payload, BaseURL: e.d.BaseURL, Action: x.action.Name,
		Debug: x.w.Debug, Properties: props, State: state,
		QueueDeadline: deadline,
	}, svc)
	if cerr := svc.Close(context.WithoutCancel(ctx)); cerr != nil {
		e.d.Log.WarnContext(ctx, "worker context services did not close", "worker", x.w.Key, "error", cerr)
	}
	if err != nil {
		return model.Outcome{Decision: model.Proceed}, fmt.Errorf("run worker %s: %w", x.w.Key, err)
	}
	return e.finish(ctx, x, out, &state)
}

// failure is an execution the engine fails itself, with code and the
// message model.ErrorFor gives it, or msg for a code that has none.
func failure(code string, msg ...string) model.RunOutput {
	c, m := model.ErrorFor(code)
	if m == "" && len(msg) > 0 {
		m = msg[0]
	}
	return model.RunOutput{ErrorCode: c, ErrorMessage: m}
}

// compile returns the program x runs: the saved source, or opts.Code. A
// source that does not compile, which only a test's can be, fails the run
// with WORKER_SCRIPT_ERROR and the compiler's message.
func (e *Engine) compile(ctx context.Context, x *execution) (model.Program, *model.RunOutput, error) {
	source := x.w.SourceCode
	if x.opts.Code != "" {
		source = x.opts.Code
	}
	plain, err := definitions.PlainSource(source)
	if err != nil {
		out := failure(model.CodeScriptError, err.Error())
		return model.Program{}, &out, nil
	}
	program, err := e.d.Compiler.Compile(ctx, plain)
	if err != nil {
		var list model.CompileErrors
		if errors.As(err, &list) {
			out := failure(model.CodeScriptError, list.Error())
			return model.Program{}, &out, nil
		}
		return model.Program{}, nil, fmt.Errorf("compile worker %s: %w", x.w.Key, err)
	}
	return program, nil, nil
}

// state reads the saved state the script starts from; unsaved code has
// none.
func (e *Engine) state(ctx context.Context, x *execution) (map[string]string, error) {
	if x.w.Key == "" {
		return map[string]string{}, nil
	}
	st, err := e.d.Store.Workers().State(ctx, x.w.Key)
	if errors.Is(err, kernel.ErrNotFound) && x.opts.TestRun {
		// A keyed test uses empty state even when its saved definition was
		// deleted between lookup and admission. It must not restore that gauge.
		if !x.opts.Unsaved && e.metrics != nil {
			e.metrics.dropWriter(x)
		}
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	return st, nil
}

// sharedChain reads the Chain whose shared keys x runs with: a test's
// chainKey, or else the Chain a saved worker belongs to now. Membership is
// read for each execution rather than taken from x.w, which a trigger may
// hold in an index built before the worker joined or left. The zero Chain
// means none, a Chain deleted since included.
func (e *Engine) sharedChain(ctx context.Context, x *execution) (model.Chain, error) {
	ws := e.d.Store.Workers()
	var (
		c   model.Chain
		err error
	)
	switch {
	case x.opts.ChainKey != "":
		c, err = ws.Chain(ctx, x.opts.ChainKey)
	case x.w.Key != "":
		c, err = ws.MemberChain(ctx, x.w.Key)
	default:
		return model.Chain{}, nil
	}
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Chain{}, nil
	}
	return c, err //nolint:wrapcheck // run names it
}

// properties are the worker's saved properties with a test's staged ones
// applied in order.
func properties(saved map[string]string, staged []definitions.Entry) map[string]string {
	out := maps.Clone(saved)
	if out == nil {
		out = map[string]string{}
	}
	for _, p := range staged {
		switch {
		case p.Remove:
			delete(out, p.Key)
		case p.Value != nil:
			out[p.Key] = *p.Value
		}
	}
	return out
}

// finish turns the sandbox's output into the outcome, saves the state,
// records the execution and counts a failure. before is the state the run
// started from; nil for a run that never reached the sandbox.
func (e *Engine) finish(ctx context.Context, x *execution, out model.RunOutput, before *map[string]string) (model.Outcome, error) {
	outcome := model.Outcome{Decision: model.Proceed, TraceID: x.trace, Ran: true}
	var retry error
	if out.ErrorCode == "" {
		normal, err := normalise(x.action, out.Value)
		if err == nil {
			err = e.saveState(ctx, x, out.StagedState, before)
		}
		var script *scriptError
		switch {
		case errors.As(err, &script):
			out.ErrorCode, out.ErrorMessage = model.CodeScriptError, script.msg
		case err != nil:
			retry = fmt.Errorf("%w: save worker %s state: %w", ErrRetry, x.w.Key, err)
			fallthrough
		default:
			normal.TraceID, normal.Ran, normal.Value = x.trace, true, out.Value
			outcome = normal
		}
	}
	if out.ErrorCode != "" {
		outcome.ErrorCode, outcome.ErrorMessage = out.ErrorCode, out.ErrorMessage
		switch {
		case out.ErrorCode == model.CodeQueueTimeout:
			retry = fmt.Errorf("%w: worker %s: %s", ErrRetry, x.w.Key, out.ErrorMessage)
		case out.ErrorCode == model.CodeKilled && out.ErrorMessage == model.MsgPoolClosing:
			retry = fmt.Errorf("%w: worker %s: %s", ErrRetry, x.w.Key, out.ErrorMessage)
		}
	}
	outcome.Logs = e.observe(ctx, x, out)
	return outcome, retry
}

// scriptError fails an execution whose script answered, but wrongly: an
// invalid status, or a state over the limits.
type scriptError struct {
	msg string
	err error
}

func (s *scriptError) Error() string { return s.msg }
func (s *scriptError) Unwrap() error { return s.err }

// saveState replaces the saved state with what a successful run left, in
// one transaction. A test run and unsaved code save none; a state over the
// limits fails the run and keeps the previous one.
func (e *Engine) saveState(ctx context.Context, x *execution, staged map[string]string, before *map[string]string) error {
	if x.opts.TestRun || x.w.Key == "" || before == nil {
		return nil
	}
	if staged == nil {
		staged = map[string]string{}
	}
	if err := model.ValidateWorkerState(staged); err != nil {
		return &scriptError{msg: err.Error(), err: err}
	}
	if maps.Equal(staged, *before) {
		return nil
	}
	ws := e.d.Store.Workers()
	err := e.d.Store.Tx(ctx, func(ctx context.Context) error {
		saved, err := ws.State(ctx, x.w.Key)
		if err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		for k := range saved {
			if _, keep := staged[k]; !keep {
				if err := ws.DeleteState(ctx, x.w.Key, k); err != nil {
					return err //nolint:wrapcheck // wrapped by the caller
				}
			}
		}
		for k, v := range staged {
			if old, ok := saved[k]; !ok || old != v {
				if err := ws.SetState(ctx, x.w.Key, k, v); err != nil {
					return err //nolint:wrapcheck // wrapped by the caller
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("replace state: %w", err)
	}
	return nil
}

// observe writes the history and debug console, counts failures and returns
// the protected console lines when the caller requested them.
func (e *Engine) observe(ctx context.Context, x *execution, out model.RunOutput) []model.LogEntry {
	x.finished = true
	if e.metrics != nil {
		e.metrics.record(ctx, x, out)
	}
	failed := out.ErrorCode != ""
	record := e.records(x, failed)
	if e.counts(x, out) {
		defer e.countFailure(ctx, x)
	}
	if !record && !x.w.Debug && !x.opts.KeepLogs {
		return nil
	}
	r, ok := e.redactor(ctx, x)
	if ok {
		out.Logs = r.logs(out.Logs)
	} else {
		out.Logs, out.Value, out.ErrorMessage = nil, nil, ""
	}
	if x.w.Debug {
		for _, l := range out.Logs {
			e.d.Log.DebugContext(ctx, "worker console", "worker", x.w.Key, "trace_id", x.trace,
				"level", l.Level, "message", l.Message)
		}
	}
	if record {
		out.Value = r.json(out.Value)
		out.ErrorMessage = r.text(out.ErrorMessage)
		e.record(ctx, x, out)
	}
	if x.opts.KeepLogs {
		return out.Logs
	}
	return nil
}

// records reports whether x is recorded (baseline rule 13; the spec's
// recording rule).
func (e *Engine) records(x *execution, failed bool) bool {
	if !e.limits.HistoryEnabled || x.w.Key == "" {
		return false
	}
	if x.opts.TestRun {
		return x.opts.ForceRecord
	}
	return failed || x.w.Debug || x.opts.ForceRecord
}

// counts reports whether out counts towards x's worker's back-off: every
// failure but a queue timeout and a pool closing, which are not the
// worker's doing, and never a test run's.
func (e *Engine) counts(x *execution, out model.RunOutput) bool {
	switch {
	case out.ErrorCode == "", x.opts.TestRun, x.w.Key == "",
		out.ErrorCode == model.CodeQueueTimeout,
		out.ErrorCode == model.CodeKilled && out.ErrorMessage == model.MsgPoolClosing:
		return false
	}
	return true
}

// redactor includes values actually issued and every configured source, including
// a value that was accessible but did not require a context call during this run.
func (e *Engine) redactor(ctx context.Context, x *execution) (redactor, bool) {
	var values []string
	x.seen.Range(func(v, _ any) bool {
		values = append(values, v.(string))
		return true
	})
	for _, s := range x.opts.StagedSecrets {
		if s.Value != nil {
			values = append(values, *s.Value)
		}
	}
	ws := e.d.Store.Workers()
	collect := func(key string, read func(context.Context, string) (map[string]string, error)) bool {
		if key == "" {
			return true
		}
		secrets, err := read(ctx, key)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return false
		}
		for _, v := range secrets {
			values = append(values, v)
		}
		return true
	}
	// A compiler diagnostic or a queue timeout can be recorded before a
	// session exists. A completed session uses its original Chain membership.
	shared := x.shared
	if shared == nil {
		c, err := e.sharedChain(ctx, x)
		if err != nil {
			return redactor{}, false
		}
		shared = &c
	}
	if !collect(x.w.Key, ws.Secrets) || !collect(shared.Key, ws.ChainSecrets) {
		e.d.Log.WarnContext(ctx, "worker secrets unreadable; the execution's output is not kept",
			"worker", x.w.Key, "trace_id", x.trace)
		return redactor{}, false
	}
	return newRedactor(values), true
}

// record writes x's history entry in its own short transaction. A failure
// to write it is logged and changes nothing else.
func (e *Engine) record(ctx context.Context, x *execution, out model.RunOutput) {
	ended := e.d.Now()
	status := model.StatusSuccess
	if out.ErrorCode != "" {
		status = model.StatusFailure
	}
	// The store keeps the error in this form, which can be longer, so it has
	// the form before truncate measures the entry and cuts it.
	message := kernel.StoredErrorText(out.ErrorMessage)
	entry := model.WorkerExecution{
		ID: x.trace, TraceID: x.trace, WorkerKey: x.w.Key, Action: x.w.Action, Trigger: x.trigger,
		Status: status, Started: x.started, Ended: ended, Duration: ended.Sub(x.started),
		Payload: x.payload, Result: out.Value, Logs: encodeLogs(out.Logs), Error: message, ErrorCode: out.ErrorCode,
		TriggeredBy: x.opts.TriggeredBy, TestRun: x.opts.TestRun, ProjectKey: x.w.ProjectKey,
	}
	if x.w.Version != nil {
		entry.ExecutedVersion = x.w.Version.Number
	}
	truncate(&entry, out.Logs, e.limits.HistoryMaxEntrySize)
	if err := e.d.Store.Workers().AddExecution(context.WithoutCancel(ctx), entry); err != nil {
		e.d.Log.WarnContext(ctx, "worker execution not recorded", "worker", x.w.Key, "trace_id", x.trace,
			"error", err)
	}
}

// countFailure counts a failure of x's worker and logs a block.
func (e *Engine) countFailure(ctx context.Context, x *execution) {
	before := x.w.BlockedUntil
	w, err := e.d.Store.Workers().RecordFailure(context.WithoutCancel(ctx), x.w.Key, e.d.Now())
	if err != nil {
		e.d.Log.WarnContext(ctx, "worker failure not counted", "worker", x.w.Key, "error", err)
		return
	}
	if w.BlockedUntil.After(before) && w.Blocked(e.d.Now()) {
		e.d.Log.WarnContext(ctx, "worker blocked after repeated failures", "worker", w.Key,
			"backoff_level", w.BackoffLevel, "blocked_until", w.BlockedUntil.UTC().Format(time.RFC3339))
	}
}

// newTraceID returns a random 128-bit id in hex: the execution's id and
// traceId, by which a rerun finds it [I].
func newTraceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
