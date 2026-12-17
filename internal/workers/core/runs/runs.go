package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// MaxHistoryItems is execution_history's default and largest maxItems
// [I]: the history keeps at most this many entries per worker
// (workers.history_max_entries' default), so one worker's whole history
// fits in one answer.
const MaxHistoryItems = 100

// genericEvent is the one action execute runs.
const genericEvent = "GENERIC_EVENT"

// ErrFailed marks a run that ran and failed: the answer is 400 with the
// errorCode and its message (Error.Msg).
var ErrFailed = errors.New("worker execution failed")

// Error is a refusal the HTTP adapter answers with Msg: 400 when Kind is
// model.ErrInvalidWorker or ErrFailed, 404 when it is kernel.ErrNotFound.
type Error struct {
	Kind error
	Msg  string
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Kind }

func invalid(format string, args ...any) error {
	return &Error{Kind: model.ErrInvalidWorker, Msg: fmt.Sprintf(format, args...)}
}

func missing(format string, args ...any) error {
	return &Error{Kind: kernel.ErrNotFound, Msg: fmt.Sprintf(format, args...)}
}

// Runner runs one worker for a trigger: the execute.Engine every trigger
// shares (EXE-01).
type Runner interface {
	Run(ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
		opts execute.RunOptions) (model.Outcome, error)
}

// Deps are the service's collaborators.
type Deps struct {
	Store port.Store
	// Compiler checks a test's code before it runs, so a source that does
	// not compile is refused with the compiler's message rather than run.
	Compiler port.Compiler
	Engine   Runner
	// HistoryEnabled is workers.history_enabled: off, no entry is listed
	// or rerun, as none is recorded.
	HistoryEnabled bool
}

// Service runs workers over HTTP (EXE-02): execute, the tests, rerun and
// the execution history. Each operation authorises the caller from the
// request's principal and Decider before it discloses anything.
type Service struct{ d Deps }

// New returns the service over d. It does no I/O.
func New(d Deps) *Service { return &Service{d: d} }

// caller is who calls, and what they administer.
type caller struct {
	p kernel.Principal
	d accessapi.Decider
}

// callerOf authenticates the request: anonymous gets 401.
func callerOf(ctx context.Context) (caller, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return caller{}, err //nolint:wrapcheck // the typed refusal carries its status
	}
	d, _ := accessapi.DeciderFrom(ctx)
	return caller{p: p, d: d}, nil
}

// platform reports a platform administrator (decision 0006). Every request
// the router serves carries a decider; without one only the principal's
// own flag grants anything.
func (c caller) platform() bool {
	if c.d == nil {
		return c.p.Admin
	}
	return c.d.ManagesProject("", accessapi.ProjectManage)
}

// manages reports the administrator of project, which must be named.
func (c caller) manages(project string) bool {
	return project != "" && c.d != nil && c.d.ManagesProject(project, accessapi.ProjectManage)
}

// lookup reads the worker key names within project: any worker when no
// project is named, and otherwise only one of that project. found is false
// for a worker that is not there.
func (s *Service) lookup(ctx context.Context, key, project string) (model.Worker, bool, error) {
	w, err := s.d.Store.Workers().Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Worker{}, false, nil
	}
	if err != nil {
		return model.Worker{}, false, fmt.Errorf("get worker %q: %w", key, err)
	}
	if project != "" && w.ProjectKey != project {
		return model.Worker{}, false, nil
	}
	return w, true, nil
}

// runnable authorises running worker key and reads it (baseline rule
// 12): a platform administrator any worker, the administrator of the
// project projectKey names that project's, and any other authenticated
// caller a shared worker. A worker that is not there is 404 to the first
// two and 403 to everyone else, who learn nothing of which workers exist.
func (s *Service) runnable(ctx context.Context, key, project string) (model.Worker, caller, error) {
	c, err := callerOf(ctx)
	if err != nil {
		return model.Worker{}, c, err
	}
	w, found, err := s.lookup(ctx, key, project)
	if err != nil {
		return model.Worker{}, c, err
	}
	switch {
	case c.platform() || c.manages(project):
		if !found {
			return model.Worker{}, c, missing("worker %s not found", key)
		}
		return w, c, nil
	case found && w.Shared:
		return w, c, nil
	}
	return model.Worker{}, c, kernel.ErrForbidden
}

// Execute runs the GENERIC_EVENT worker key with payload as its data
// (POST /worker/api/v1/execute/{workerKey}). A worker of another action, a
// disabled worker and a blocked one are refused [I]; a run that fails is
// ErrFailed, and the engine has recorded it.
func (s *Service) Execute(ctx context.Context, key, project string, payload json.RawMessage) (model.Outcome, error) {
	w, c, err := s.runnable(ctx, key, project)
	if err != nil {
		return model.Outcome{}, err
	}
	if name, _ := catalogue.Canonical(string(w.Action)); name != genericEvent {
		return model.Outcome{}, invalid("worker %s is not an HTTP-triggered worker", key)
	}
	return s.run(ctx, w, model.TriggerHTTP, payload, execute.RunOptions{TriggeredBy: c.p.Name})
}

// Rerun runs worker key's current source again with the payload of the
// recorded execution whose traceId is historyID (POST
// /worker/api/v1/rerun/{workerKey}), for a worker of any action [I]. It is
// a real execution: recorded as usual, or always with forceRecord, and
// counted towards the back-off. A before-action's decision is returned and
// applied to nothing.
func (s *Service) Rerun(ctx context.Context, key, project, historyID string, forceRecord bool) (model.Outcome, error) {
	w, c, err := s.runnable(ctx, key, project)
	if err != nil {
		return model.Outcome{}, err
	}
	if historyID == "" {
		return model.Outcome{}, invalid("historyEntryId is required")
	}
	if !s.d.HistoryEnabled {
		return model.Outcome{}, missing("execution %s not found", historyID)
	}
	e, err := s.d.Store.Workers().ExecutionByTrace(ctx, historyID)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || (err == nil && e.WorkerKey != w.Key):
		return model.Outcome{}, missing("execution %s not found", historyID)
	case err != nil:
		return model.Outcome{}, fmt.Errorf("read execution %s: %w", historyID, err)
	}
	if len(e.Payload) == 0 {
		// The history drops an entry's payload last, when cutting its logs
		// and result to the entry size was not enough.
		return model.Outcome{}, invalid("execution %s has no recorded input", historyID)
	}
	return s.run(ctx, w, model.TriggerRerun, e.Payload, execute.RunOptions{TriggeredBy: c.p.Name, ForceRecord: forceRecord})
}

// run runs w through the engine and maps what stops it: disabled and
// blocked are refusals, a failed run is ErrFailed. A queue timeout fails
// the run like any limit; only a run that never got an answer is an
// error.
func (s *Service) run(
	ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage, opts execute.RunOptions,
) (model.Outcome, error) {
	out, err := s.d.Engine.Run(ctx, w, t, payload, opts)
	switch {
	case errors.Is(err, execute.ErrNotRunnable):
		return out, invalid("worker %s is disabled", w.Key)
	case errors.Is(err, execute.ErrBlocked):
		return out, invalid("worker %s is blocked until %s", w.Key, w.BlockedUntil.UTC().Format(time.RFC3339))
	case err != nil && (!errors.Is(err, execute.ErrRetry) || !out.Failed()):
		return out, fmt.Errorf("run worker %s: %w", w.Key, err)
	case !out.Ran:
		// Only a request from inside this worker's own run, or one past
		// workers.max_call_depth, reaches here: the engine skipped it.
		return out, invalid("worker %s was not run: it is already running in this call chain, "+
			"or the chain is at its depth limit", w.Key)
	case out.Failed():
		return out, failed(out)
	}
	return out, nil
}

// failed is the refusal of a failed run: its errorCode and message [I].
func failed(out model.Outcome) error {
	msg := out.ErrorCode
	if out.ErrorMessage != "" {
		msg += ": " + out.ErrorMessage
	}
	return &Error{Kind: ErrFailed, Msg: msg}
}

// TestRequest is one test run as the request sent it.
type TestRequest struct {
	// Key is the worker the test names; empty for POST /worker/api/v1/test.
	Key string
	// Project is the projectKey query.
	Project string
	// Action is the action name, an alias included; Application is the v2
	// body's action.application, empty for v1.
	Action      string
	Application string
	// Code is the script, plain or base64:<encoded>.
	Code string
	// Data is the input; nil when the body sent none.
	Data json.RawMessage
	// Chain is the chainKey JFrog added to the v1 test bodies in 2026-W50;
	// nil when the body sent none.
	Chain            *string
	StagedSecrets    []definitions.Entry
	StagedProperties []definitions.Entry
	// Debug is the debug query: the answer carries the run's console
	// lines, and a saved worker's run is recorded as a test run.
	Debug bool
}

// TestResult is a test run's outcome and the action whose key it answers
// under.
type TestResult struct {
	Action  catalogue.Action
	Outcome model.Outcome
}

// Test runs a test's code without side effects (baseline rule 13): a
// platformHttp write is refused, and no state, failure count or back-off
// moves. Code that does not compile, or imports, is refused with the
// compiler's message. A script error is the result's to report; a limit is
// ErrFailed [I].
//
// Without a key (POST /worker/api/v1/test) the code runs alone, for a
// platform administrator. With one (v1 and v2 test/{workerKey}) a platform
// administrator, or the administrator of the project projectKey names, runs
// supplied code with saved secrets and properties overlaid by staged ones
// when definitions.CanAuthor lets it: full execution scope, and for a
// project administrator the saved worker's creator.
// A key no worker has runs as unsaved code with the staged ones alone, as
// `jf worker test-run` does before the first deploy [J] [I]. Only a saved
// worker's run sent with Debug is recorded.
func (s *Service) Test(ctx context.Context, in TestRequest) (TestResult, error) {
	c, err := callerOf(ctx)
	if err != nil {
		return TestResult{}, err
	}
	if !c.platform() && (in.Key == "" || !c.manages(in.Project)) {
		return TestResult{}, kernel.ErrForbidden
	}
	w := model.Worker{Key: in.Key, ProjectKey: in.Project}
	saved := false
	if in.Key != "" {
		got, err := s.d.Store.Workers().Get(ctx, in.Key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// The CLI tests a new key before its first deploy.
		case err != nil:
			return TestResult{}, fmt.Errorf("get worker %q: %w", in.Key, err)
		case in.Project != "" && got.ProjectKey != in.Project:
			return TestResult{}, missing("worker %s not found", in.Key)
		case !definitions.CanAuthor(c.p, c.platform(), got.CreatedBy):
			return TestResult{}, kernel.ErrForbidden
		default:
			w, saved = got, true
		}
	}
	action, err := s.validate(ctx, in)
	if err != nil {
		return TestResult{}, err
	}
	chain, err := s.testChain(ctx, w, in.Chain)
	if err != nil {
		return TestResult{}, err
	}
	// The request's action is the one whose types the test exercises.
	w.Action = model.WorkerAction(action.Name)
	out, err := s.d.Engine.Run(ctx, w, model.TriggerTest, in.Data, execute.RunOptions{
		TriggeredBy: c.p.Name, TestRun: true, Unsaved: !saved, ForceRecord: saved && in.Debug, KeepLogs: in.Debug,
		StagedSecrets: in.StagedSecrets, StagedProperties: in.StagedProperties, Code: in.Code,
		ChainKey: chain,
	})
	switch {
	case err != nil && (!errors.Is(err, execute.ErrRetry) || !out.Failed()):
		return TestResult{}, fmt.Errorf("test worker %s: %w", in.Key, err)
	case !out.Ran:
		return TestResult{}, invalid("worker %s was not run: it is already running in this call chain, "+
			"or the chain is at its depth limit", in.Key)
	case out.Failed() && !scriptFault(out.ErrorCode):
		return TestResult{}, failed(out)
	}
	return TestResult{Action: action, Outcome: out}, nil
}

// testChain checks a test's chainKey and returns the Chain the run takes
// its shared keys from; empty when none was sent, so that a member runs
// with its own Chain's keys. As the test definitions document
// (executeworkertest.md, WorkerTestRunPayload): a worker that belongs to a
// Chain accepts only its own; for a worker in no Chain, an unsaved one
// included, the Chain must be of the worker's project, and a worker with no
// project may use any. Each refusal is 400, as is a Chain that does not
// exist. The check follows the worker lookup so that a worker outside the
// project still answers 404, and an empty key is refused as the spec's
// minLength refuses it.
func (s *Service) testChain(ctx context.Context, w model.Worker, chain *string) (string, error) {
	switch {
	case chain == nil:
		return "", nil
	case *chain == "":
		return "", invalid("chainKey must not be empty")
	}
	c, err := s.d.Store.Workers().Chain(ctx, *chain)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "", invalid("chain %s does not exist", *chain)
	case err != nil:
		return "", fmt.Errorf("get chain %s: %w", *chain, err)
	case w.ChainKey != "" && w.ChainKey != c.Key:
		return "", invalid("worker %s belongs to chain %s, not to chain %s", w.Key, w.ChainKey, c.Key)
	case w.ChainKey == "" && w.ProjectKey != "" && c.ProjectKey != w.ProjectKey:
		return "", invalid("chain %s belongs to another project than the worker", c.Key)
	}
	return c.Key, nil
}

// scriptFault reports a failure of the script itself, which a test reports
// in its result, as opposed to a limit or the pool, which the spec answers
// with 400 [I].
func scriptFault(code string) bool {
	return code == model.CodeScriptError || code == model.CodeFloatingPromise
}

// validate checks a test request and compiles its code, returning the
// action it names.
func (s *Service) validate(ctx context.Context, in TestRequest) (catalogue.Action, error) {
	switch {
	case in.Code == "":
		return catalogue.Action{}, invalid("code is required")
	case in.Action == "":
		return catalogue.Action{}, invalid("action is required")
	case in.Data == nil:
		return catalogue.Action{}, invalid("data is required")
	}
	action, ok := catalogue.Lookup(in.Action)
	if !ok {
		return catalogue.Action{}, invalid("action %q is not a worker action", in.Action)
	}
	if in.Application != "" && in.Application != string(action.Application) {
		return catalogue.Action{}, invalid("action.application %q is not %q, the application of %s",
			in.Application, action.Application, action.Name)
	}
	plain, err := definitions.PlainSource(in.Code)
	if err != nil {
		return catalogue.Action{}, invalid("code is not valid base64 after %q", "base64:")
	}
	if _, err := s.d.Compiler.Compile(ctx, plain); err != nil {
		var list model.CompileErrors
		if errors.As(err, &list) {
			return catalogue.Action{}, invalid("%s", list.Error())
		}
		return catalogue.Action{}, fmt.Errorf("compile test code: %w", err)
	}
	return action, nil
}

// HistoryQuery is execution_history's parameters.
type HistoryQuery struct {
	Worker  string
	Project string
	// IncludeTests is showTestRun.
	IncludeTests bool
	// Start and End are epoch milliseconds, nil when not sent.
	Start, End *int64
	// MaxItems is maxItems, zero when not sent.
	MaxItems int
}

// History lists recorded executions newest first (GET
// /worker/api/v1/execution_history) to a platform administrator, and to
// the administrator of the project Project names that project's. While
// the history is disabled the list is empty.
func (s *Service) History(ctx context.Context, q HistoryQuery) ([]model.WorkerExecution, error) {
	c, err := callerOf(ctx)
	if err != nil {
		return nil, err
	}
	if !c.platform() && !c.manages(q.Project) {
		return nil, kernel.ErrForbidden
	}
	if !s.d.HistoryEnabled {
		return []model.WorkerExecution{}, nil
	}
	limit := q.MaxItems
	if limit <= 0 || limit > MaxHistoryItems {
		limit = MaxHistoryItems
	}
	eq := port.ExecutionQuery{
		Worker: q.Worker, ProjectKey: q.Project, IncludeTests: q.IncludeTests, MetadataOnly: true, Page: kernel.Page{Limit: limit},
	}
	if q.Start != nil {
		eq.From = time.UnixMilli(*q.Start)
	}
	if q.End != nil {
		// Inclusive on the millisecond the entry reports as
		// startTimeMillis: the stores keep microseconds.
		eq.To = time.UnixMilli(*q.End).Add(time.Millisecond - time.Microsecond)
	}
	list, _, err := s.d.Store.Workers().Executions(ctx, eq)
	if err != nil {
		return nil, fmt.Errorf("list executions: %w", err)
	}
	if list == nil {
		list = []model.WorkerExecution{}
	}
	return list, nil
}
