package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	"golang.org/x/net/http/httpguts"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// RefreshInterval is how often the index is read again from the store, for
// definitions another instance changed [I]: JFrog documents no propagation
// delay, and a commit on this instance refreshes it at once (Observe).
const RefreshInterval = 10 * time.Second

// Runner runs one worker: execute.Engine.Run.
type Runner interface {
	Run(ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
		opts execute.RunOptions) (model.Outcome, error)
}

// Deps are the gate's collaborators.
type Deps struct {
	Meters metric.MeterProvider
	// Store lists the enabled workers the index holds.
	Store port.Store
	// Runner runs the matching workers; the module passes its engine.
	Runner Runner
	// Log is artifactweave.workers: a before-action that did not decide is
	// a WARN line naming the worker and its trace id.
	Log *slog.Logger
	// Now is the clock blocks are judged by; time.Now when nil.
	Now func() time.Time
	// Interval overrides RefreshInterval; tests shorten it.
	Interval time.Duration
}

// Gate is the workers module's artapi.Gate (HOOK-01): it answers Wants from
// an in-memory index of the enabled workers, so a download that no worker
// wants reads no store and starts no helper, and runs the matching workers
// through the engine in Before.
type Gate struct {
	metrics *beforeMetrics
	d       Deps
	ix      atomic.Pointer[index]
	// mu orders refreshes, so a slow read that started before a commit
	// never replaces the index a later one built.
	mu sync.Mutex
	// unfiltered are the keys Refresh last left out for want of the
	// repository filter their action requires, so each is logged once
	// rather than every RefreshInterval. Guarded by mu.
	unfiltered map[string]bool
	// stop ends the refresh loop Start began; nil before it.
	stop chan struct{}
	done chan struct{}
}

var _ artapi.Gate = (*Gate)(nil)

// New returns a gate over d with an empty index. It does no I/O.
func New(d Deps) *Gate {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Interval <= 0 {
		d.Interval = RefreshInterval
	}
	g := &Gate{d: d, metrics: newBeforeMetrics(d.Meters)}
	g.ix.Store(&index{})
	return g
}

// index is the enabled workers by canonical action, each list in key
// order.
type index struct {
	byAction map[string][]entry
}

// entry is one indexed worker with its filter compiled.
type entry struct {
	w model.Worker
	// filtered is false for a build-info action's worker, whose filter is
	// ignored (catalogue.BuildScoped, HOOK-07).
	filtered bool
	// repository is set for a repository action, whose filter selects
	// the changed repository and ignores the path patterns [I] (HOOK-06).
	repository bool
	include    []antpath.Pattern
	exclude    []antpath.Pattern
}

// Refresh rebuilds the index from the store.
//
// An enabled worker without the repository filter its action requires is
// left out, with one WARN line: a save refuses such a worker, but one stored
// before its action's filter became mandatory (BEFORE_REPO_CREATE, #2301)
// may remain, and indexing it would run it for every repository, which the
// filter rule exists to prevent [I]. Saving it with a filter, or disabled,
// brings it back. Startup is not refused, so the server still serves the
// definitions API that fixes it.
func (g *Gate) Refresh(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	all, err := g.d.Store.Workers().List(ctx, port.WorkerFilter{EnabledOnly: true})
	if err != nil {
		return fmt.Errorf("index the enabled workers: %w", err)
	}
	ix := &index{byAction: map[string][]entry{}}
	unfiltered := map[string]bool{}
	for _, w := range all {
		action := canonical(w.Action)
		a, _ := catalogue.Lookup(action)
		if a.MandatoryFilter && a.FilterType == catalogue.FilterRepo && !w.Filter.Present {
			unfiltered[w.Key] = true
			if !g.unfiltered[w.Key] {
				g.d.Log.WarnContext(ctx, "worker not run: its action requires a repository filter",
					"worker", w.Key, "action", action)
			}
			continue
		}
		e := entry{
			w: w, filtered: a.FilterType == catalogue.FilterRepo && w.Filter.Present && !catalogue.BuildScoped(action),
			repository: catalogue.RepositoryScoped(action),
		}
		for _, p := range w.Filter.IncludePatterns {
			e.include = append(e.include, antpath.CompilePattern(p))
		}
		for _, p := range w.Filter.ExcludePatterns {
			e.exclude = append(e.exclude, antpath.CompilePattern(p))
		}
		ix.byAction[action] = append(ix.byAction[action], e)
	}
	for _, list := range ix.byAction {
		slices.SortFunc(list, func(a, b entry) int { return strings.Compare(a.w.Key, b.w.Key) })
	}
	g.ix.Store(ix)
	g.unfiltered = unfiltered
	return nil
}

// Observe is a definitions.Observer: every committed change refreshes the
// index, so a save on this instance gates the next download.
func (g *Gate) Observe(ctx context.Context, _, _ *model.Worker) {
	if err := g.Refresh(ctx); err != nil {
		g.d.Log.WarnContext(ctx, "worker gate index not refreshed", "error", err)
	}
}

// Start reads the index and refreshes it every interval until Stop, for
// the changes other instances make. A failed first read is returned; the
// loop keeps trying.
func (g *Gate) Start(ctx context.Context) error {
	err := g.Refresh(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stop != nil {
		return err
	}
	g.stop, g.done = make(chan struct{}), make(chan struct{})
	bg := context.WithoutCancel(ctx)
	go g.loop(bg, g.stop, g.done)
	return err
}

func (g *Gate) loop(ctx context.Context, stop, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(g.d.Interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if err := g.Refresh(ctx); err != nil {
				g.d.Log.WarnContext(ctx, "worker gate index not refreshed", "error", err)
			}
		}
	}
}

// Stop ends the refresh loop and waits for it.
func (g *Gate) Stop() {
	g.mu.Lock()
	stop, done := g.stop, g.done
	g.stop, g.done = nil, nil
	g.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}

// canonical is the action an alias names, the action itself otherwise.
func canonical(a model.WorkerAction) string {
	if name, ok := catalogue.Canonical(string(a)); ok {
		return name
	}
	return string(a)
}

// Wants reports whether an enabled, unblocked worker of action could run
// for itemPath in repoKey. The repository's class is unknown here, so a
// worker whose any* switch is set counts for every repository; Before
// checks the class. An empty itemPath matches the repository whatever the
// worker's patterns.
func (g *Gate) Wants(action, repoKey, itemPath string) bool {
	list := g.ix.Load().byAction[action]
	if len(list) == 0 {
		return false
	}
	now := g.d.Now()
	for i := range list {
		e := &list[i]
		if e.w.Blocked(now) {
			continue
		}
		if !e.filtered {
			return true
		}
		f := e.w.Filter
		if !slices.Contains(f.RepoKeys, repoKey) && !f.AnyRepository() {
			continue
		}
		if itemPath == "" || e.paths(itemPath) {
			return true
		}
	}
	return false
}

// Has reports whether any enabled worker of action is indexed, whatever
// its filter and block: a map lookup, for a caller that decides whether
// to watch an operation at all before it knows the repository (HOOK-09).
func (g *Gate) Has(action string) bool { return len(g.ix.Load().byAction[action]) > 0 }

// paths reports whether itemPath matches an include pattern, or there is
// none, and no exclude pattern: model.WorkerFilter.Matches's rule, with the
// patterns compiled once.
func (e *entry) paths(itemPath string) bool {
	match := func(p antpath.Pattern) bool { return p.Match(itemPath) }
	if len(e.include) > 0 && !slices.ContainsFunc(e.include, match) {
		return false
	}
	return !slices.ContainsFunc(e.exclude, match)
}

// selects reports whether e's filter selects itemPath in repoKey of class.
func (e *entry) selects(repoKey string, class repo.Class, itemPath string) bool {
	if !e.filtered {
		return true
	}
	f := e.w.Filter
	repoOK := slices.Contains(f.RepoKeys, repoKey) ||
		(f.AnyLocal != nil && *f.AnyLocal && class == repo.Local) ||
		(f.AnyRemote != nil && *f.AnyRemote && class == repo.Remote) ||
		(f.AnyFederated != nil && *f.AnyFederated && class == repo.Federated)
	return repoOK && (e.repository || e.paths(itemPath))
}

// Before runs every worker of req.Action whose filter selects req's item,
// in key order (the order is [I]; JFrog allows up to ten workers per
// action and documents none):
//   - the first STOP ends the run and refuses, with its message;
//   - WARN messages accumulate, joined by "; ";
//   - the first non-empty modifiedRepoPath wins.
//
// A worker that fails, is blocked or is skipped because it is on the call
// chain does not refuse: the operation proceeds [I], and a failure or a
// block is a WARN line naming the worker and the trace id. The engine
// records the failure (EXE-01).
func (g *Gate) Before(ctx context.Context, req artapi.GateRequest) (decision artapi.GateDecision, err error) {
	list := g.ix.Load().byAction[req.Action]
	if len(list) == 0 {
		return decision, nil
	}
	if g.metrics != nil {
		start := time.Now()
		defer func() {
			g.metrics.record(ctx, req.Action, decision, err, time.Since(start))
		}()
	}
	var class repo.Class
	if t, ok := req.Payload.(artapi.GateTarget); ok {
		class = t.GateClass()
	}
	// A BEFORE_REPO_CREATE's repository does not exist yet, so its
	// project, which a project worker's reach needs, is the payload's.
	var owner string
	if p, ok := req.Payload.(artapi.RepositoryPayload); ok && p.Metadata.Project != nil {
		owner = *p.Metadata.Project
	}
	var payload json.RawMessage
	var warnings []string
	for i := range list {
		e := &list[i]
		if !e.selects(req.RepoKey, class, req.Path) {
			continue
		}
		if payload == nil {
			b, err := json.Marshal(req.Payload)
			if err != nil {
				return decision, fmt.Errorf("encode the %s payload: %w", req.Action, err)
			}
			payload = b
		}
		out, err := g.d.Runner.Run(ctx, e.w, model.TriggerEvent, payload, execute.RunOptions{
			TriggeredBy: req.Principal.Name,
			Target:      &execute.Target{RepoKey: req.RepoKey, Class: class, Path: req.Path, Owner: owner},
		})
		switch {
		case err != nil && ctx.Err() != nil:
			// The client went away: nothing is served whatever the gate says.
			return decision, fmt.Errorf("run worker %s: %w", e.w.Key, err)
		case err != nil:
			g.d.Log.WarnContext(ctx, "before-action worker did not decide; the operation proceeds",
				"worker", e.w.Key, "action", req.Action, "trace_id", out.TraceID, "error", err)
			continue
		case out.Failed():
			g.d.Log.WarnContext(ctx, "before-action worker failed; the operation proceeds",
				"worker", e.w.Key, "action", req.Action, "trace_id", out.TraceID,
				"error_code", out.ErrorCode, "error", out.ErrorMessage)
			continue
		}
		switch out.Decision {
		case model.Stop:
			return artapi.GateDecision{
				Outcome: artapi.GateRefuse, Message: out.Message, Worker: e.w.Key,
			}, nil
		case model.Warn:
			msg := out.Message
			if msg == "" {
				msg = fmt.Sprintf("Worker '%s' returned a warning", e.w.Key)
			}
			warnings = append(warnings, msg)
			decision.Warned = append(decision.Warned, e.w.Key)
		}
		if decision.ModifiedRepoPath == "" && len(out.ModifiedRepoPath) > 0 {
			p, err := ModifiedRepoPath(out.ModifiedRepoPath)
			if err != nil {
				g.d.Log.WarnContext(ctx, "before-action worker returned an unusable modifiedRepoPath; ignored",
					"worker", e.w.Key, "action", req.Action, "trace_id", out.TraceID, "error", err)
			}
			decision.ModifiedRepoPath = p
			if p != "" {
				decision.ModifiedBy = e.w.Key
			}
		}
		if len(out.RequestHeaders) > 0 {
			g.addRequestHeaders(ctx, &decision, e.w.Key, req.Action, out)
		}
	}
	if len(warnings) > 0 {
		decision.Outcome, decision.Message = artapi.GateWarn, strings.Join(warnings, "; ")
	}
	return decision, nil
}

// addRequestHeaders adds the headers worker returned for an upstream
// request (HOOK-10) to d: the first worker in key order to name a header
// keeps it [I], as the first modifiedRepoPath wins. A header a worker may
// not set (artapi.RemoteHeaderAllowed) and a value that is not a header
// map are dropped with a WARN line.
func (g *Gate) addRequestHeaders(
	ctx context.Context, d *artapi.GateDecision, worker, action string, out model.Outcome,
) {
	h, err := RequestHeaders(out.RequestHeaders)
	if err != nil {
		g.d.Log.WarnContext(ctx, "before-action worker returned unusable headers; ignored",
			"worker", worker, "action", action, "trace_id", out.TraceID, "error", err)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(h)) {
		canonical := http.CanonicalHeaderKey(name)
		switch {
		case !artapi.RemoteHeaderAllowed(canonical):
			g.d.Log.WarnContext(ctx, "before-action worker set a header it may not set; dropped",
				"worker", worker, "action", action, "trace_id", out.TraceID, "header", canonical)
			continue
		case d.RequestHeaders.Values(canonical) != nil:
			continue
		}
		if d.RequestHeaders == nil {
			d.RequestHeaders = http.Header{}
		}
		d.RequestHeaders[canonical] = h[name]
	}
}

// errRequestHeaders is a worker's headers that are not a header map.
var errRequestHeaders = errors.New("headers are not a map of header names to values")

// RequestHeaders reads a worker's headers (or requestHeaders) for an
// upstream request: JFrog's samples type them as { [name]: Header }, each
// {value: string[]} [D]; a bare string or array of strings per name is
// accepted too [I]. A value that is no header map is an error; a header
// that is not a valid name or holds an invalid value is too, so that the
// request is never sent with it.
func RequestHeaders(raw json.RawMessage) (http.Header, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, errRequestHeaders
	}
	out := make(http.Header, len(obj))
	for name, v := range obj {
		var values []string
		var header struct {
			Value []string `json:"value"`
		}
		var one string
		switch {
		case json.Unmarshal(v, &header) == nil && header.Value != nil:
			values = header.Value
		case json.Unmarshal(v, &one) == nil:
			values = []string{one}
		case json.Unmarshal(v, &values) == nil:
		default:
			return nil, fmt.Errorf("%w: %s", errRequestHeaders, name)
		}
		if !httpguts.ValidHeaderFieldName(name) {
			return nil, fmt.Errorf("%w: invalid name %q", errRequestHeaders, name)
		}
		for _, value := range values {
			if !httpguts.ValidHeaderFieldValue(value) {
				return nil, fmt.Errorf("%w: invalid value of %s", errRequestHeaders, name)
			}
		}
		if len(values) > 0 {
			out[name] = values
		}
	}
	return out, nil
}

// errModifiedRepoPath is a modifiedRepoPath that names no repository path.
var errModifiedRepoPath = errors.New("modifiedRepoPath names no repository path")

// ModifiedRepoPath reads a worker's modifiedRepoPath as "repo/path": the
// catalogue types it as a RepoPath object, {key, path}, and JFrog's sample
// returns one; a string "repo/path" is accepted too [I]. A value that names
// no repository and path is an error, and the request proceeds unchanged.
func ModifiedRepoPath(raw json.RawMessage) (string, error) {
	var key, p string
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		key, p, _ = strings.Cut(strings.TrimPrefix(s, "/"), "/")
	} else {
		var obj struct {
			Key  string `json:"key"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("%w: %s", errModifiedRepoPath, string(raw))
		}
		key, p = obj.Key, strings.TrimPrefix(obj.Path, "/")
	}
	if key == "" || p == "" || strings.Contains(key, ":") {
		return "", fmt.Errorf("%w: %s", errModifiedRepoPath, string(raw))
	}
	return key + "/" + p, nil
}
