package workers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	workershttp "github.com/weaveplatform/artifactweave/internal/workers/adapters/http"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/gate"
	"github.com/weaveplatform/artifactweave/internal/workers/core/history"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
	wschedule "github.com/weaveplatform/artifactweave/internal/workers/core/schedule"
)

// Store is the workers metadata: definitions, state, secrets and
// executions, with the platform's schedule positions and work queue that
// scheduled workers run through.
type Store interface {
	wschedule.Store
}

// Deps supplies the module's store, compiler, the access module's
// authorizer and projects, the workers.* limits and a logger.
type Deps struct {
	Revocation *revocation.Set
	// Meters is where the module registers its metrics (decision 0016); nil registers none.
	Meters metric.MeterProvider
	Store  Store
	// Compiler compiles a worker's source on every save (decision 0026,
	// Compilation): internal/app passes sandbox.NewTranspiler with
	// workers.source_limit.
	Compiler port.Compiler
	// Authorizer is the access module's permission check. No operation
	// uses it yet: the API-02 and API-03 operations authorise through the
	// request's Decider.
	Authorizer accessapi.Authorizer
	// Projects tells whether a project exists, for project workers; nil
	// refuses every project worker.
	Projects accessapi.Projects
	// Limits are the workers.* settings (config.WorkerLimits);
	// workersapi.DefaultLimits when zero. Their HTTPAllowList is the hosts
	// a worker's axios client may reach.
	Limits workersapi.Limits
	// Tokens issues and revokes each execution's platformToken; nil leaves
	// workers without one.
	Tokens accessapi.Tokens
	// Identity tells whether a worker's creator may still act, before a
	// platformToken is issued for them; nil leaves workers without one.
	Identity accessapi.Identity
	// BaseURL is base_url: context.baseUrl, and the origin platformHttp
	// reaches and axios never does.
	BaseURL string
	// Sandbox runs worker programs: internal/app passes the worker-host
	// pool built from Limits, and closes it at shutdown. Nil until a
	// caller needs one; Ready then checks only the store.
	Sandbox port.Sandbox
	// Now is the clock of scheduled workers: their schedule positions and
	// the missed-occurrence rule. internal/app passes the platform
	// scheduler's, so a test moves both; time.Now when nil.
	Now func() time.Time
	// Work is the work queue after-actions run through: the event
	// consumer and Dispatch queue into it. Nil leaves Subscribe and
	// Dispatch refusing.
	Work *work.Queue
	// Repositories gives an event's repository its class, which a
	// worker's filter matches.
	Repositories artifactsapi.Repositories
	// Properties reads a landed item's properties for an AFTER_COPY or
	// AFTER_MOVE worker's input, and an item's values of a key for an
	// AFTER_PROPERTY_CREATE worker's; without it the inputs carry none.
	Properties artifactsapi.PropertyReader
	// Builds reads a published run's document for an
	// AFTER_BUILD_INFO_SAVE worker's input; without it the input carries
	// no build.
	Builds artifactsapi.BuildDocuments
	Log    *slog.Logger
}

var (
	errNoStore    = errors.New("workers: Deps.Store is required")
	errNoCompiler = errors.New("workers: Deps.Compiler is required")
	errNoQueue    = errors.New("no work queue")
)

// Module owns workers: their catalogue, definitions and executions.
// Construction does no I/O and starts no goroutine.
type Module struct {
	deps        Deps
	definitions *definitions.Service
	contexts    *runctx.Runtime
	// engine, activation, gate and schedules exist only with a Sandbox.
	engine     *execute.Engine
	activation *execute.Activation
	gate       *gate.Gate
	tokenGate  *gate.TokenGate
	schedules  *wschedule.Scheduler
	after      *afteraction.Service
	// downloads is the after-download hook (HOOK-09); nil without a
	// Sandbox and a work queue.
	downloads *afteraction.Downloads
	sampler   *savedSampler
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	if d.Meters == nil {
		d.Meters = noop.NewMeterProvider()
	}
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Compiler == nil {
		return nil, errNoCompiler
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if reflect.ValueOf(d.Limits).IsZero() {
		d.Limits = workersapi.DefaultLimits()
	}
	// A nil Repositories leaves Reach without its owner reader, which
	// refuses project workers that name repositories and runs none for a
	// repository's event, rather than letting one reach every repository.
	var reach definitions.Reacher
	if d.Repositories != nil && d.Projects != nil {
		reach = definitions.Reach{Repositories: d.Repositories, Projects: d.Projects}
	}
	contexts, err := runctx.New(runctx.Deps{
		Revocation: d.Revocation,
		Tokens:     d.Tokens, Identity: d.Identity, Store: d.Store, BaseURL: d.BaseURL,
		AllowList: d.Limits.HTTPAllowList, Log: d.Log,
	})
	if err != nil {
		return nil, fmt.Errorf("workers: %w", err)
	}
	m := &Module{deps: d, contexts: contexts}
	defDeps := definitions.Deps{Store: d.Store, Compiler: d.Compiler, Projects: d.Projects, Reach: reach}
	if d.Sandbox != nil {
		m.engine = execute.New(execute.Deps{
			Meters: d.Meters,
			Store:  d.Store, Compiler: d.Compiler, Sandbox: d.Sandbox, BaseURL: d.BaseURL, Limits: d.Limits, Reach: reach,
			Log: d.Log, Services: func(e runctx.Execution) execute.Session { return contexts.Services(e) },
		})
		defDeps.Forget = m.engine.Forget
	}
	defs := definitions.New(defDeps)
	m.definitions = defs
	if m.engine != nil {
		m.activation = &execute.Activation{Store: d.Store, Sandbox: d.Sandbox, Log: d.Log}
		defs.Observe(m.activation.Observe)
		m.gate = gate.New(gate.Deps{Store: d.Store, Runner: m.engine, Log: d.Log, Meters: d.Meters})
		defs.Observe(m.gate.Observe)
		m.schedules = &wschedule.Scheduler{Store: d.Store, Engine: m.engine, Now: d.Now, Log: d.Log}
		defs.Observe(m.schedules.Observe)
		m.after = &afteraction.Service{
			Store: d.Store, Repositories: d.Repositories, Properties: d.Properties, Builds: d.Builds, Engine: m.engine,
			BaseURL: d.BaseURL, Log: d.Log,
		}
		if d.Work != nil {
			m.after.Queue = d.Work
			m.tokenGate = m.gate.Tokens(d.Work)
			m.downloads = &afteraction.Downloads{
				Index: m.gate, Dispatch: m.after, Limit: d.Limits.PayloadLimit, Log: d.Log,
			}
		} else {
			m.tokenGate = m.gate.Tokens(nil)
		}
	}
	return m, nil
}

// Engine returns the execution engine every trigger runs workers through
// (EXE-01); nil without a Sandbox.
func (m *Module) Engine() *execute.Engine { return m.engine }

// Gates returns the before-action gate (HOOK-01) that internal/app
// registers with the artifacts module; nil without a Sandbox, which leaves
// every gated operation proceeding.
func (m *Module) Gates() artifactsapi.Gate {
	if m.gate == nil {
		return nil
	}
	return m.gate
}

// TokenGate returns the token gate (HOOK-08) that internal/app registers
// with the access module; nil without a Sandbox, which leaves every token
// operation proceeding.
func (m *Module) TokenGate() accessapi.TokenGate {
	if m.tokenGate == nil {
		return nil
	}
	return m.tokenGate
}

// AfterHook returns the after-download hook (HOOK-09) that internal/app
// registers with the artifacts module; nil without a Sandbox and a work
// queue, which leaves downloads staging nothing.
func (m *Module) AfterHook() artifactsapi.AfterHook {
	if m.downloads == nil {
		return nil
	}
	return m.downloads
}

// RemoteHooks returns the remote hooks (HOOK-10) that internal/app
// registers with the artifacts module: the before-remote actions over the
// gate, and AFTER_REMOTE_DOWNLOAD through the after-download hook, which
// stages nothing without a work queue. Nil without a Sandbox, which
// leaves every remote exchange as it was.
func (m *Module) RemoteHooks() artifactsapi.RemoteHooks {
	if m.gate == nil {
		return nil
	}
	if m.downloads == nil {
		return m.gate.Remote(nil)
	}
	return m.gate.Remote(m.downloads)
}

// Activate starts the sandbox's helpers when an enabled worker exists, and
// leaves them stopped otherwise; later saves and deletes keep that true.
// It also reads the gate's index and starts its refresh, which Close
// stops. internal/app calls it once at start-up, after the store opens.
func (m *Module) Activate(ctx context.Context) error {
	if m.activation == nil {
		return nil
	}
	if err := m.activation.Sync(ctx); err != nil {
		return fmt.Errorf("workers: %w", err)
	}
	if err := m.gate.Start(ctx); err != nil {
		return fmt.Errorf("workers: %w", err)
	}
	return nil
}

// ScheduleHandlers supplies the platform scheduler's handler of scheduled
// workers (EXE-03); none without a Sandbox.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	if m.schedules == nil {
		return map[string]schedule.Handler{}
	}
	return map[string]schedule.Handler{wschedule.Kind: m.schedules.Handle}
}

// ReconcileSchedules brings every scheduled worker's schedule in line with
// its definition, and removes the schedules of workers that are gone,
// repairing a crash between a save and its observer. internal/app calls it
// once at start-up, before the platform scheduler dispatches.
func (m *Module) ReconcileSchedules(ctx context.Context) error {
	if m.schedules == nil {
		return nil
	}
	if err := m.schedules.Reconcile(ctx); err != nil {
		return fmt.Errorf("workers: %w", err)
	}
	return nil
}

// Subscribe subscribes the after-actions consumer (afteraction.Consumer)
// to the event topics that trigger AFTER_* workers. internal/app calls it
// before the bus freezes its subscriptions; nothing without a Sandbox.
func (m *Module) Subscribe(bus *events.Bus) error {
	if m.after == nil {
		return nil
	}
	if m.after.Queue == nil || m.after.Repositories == nil {
		return fmt.Errorf("workers: after-actions need a work queue and the repositories: %w", errNoQueue)
	}
	if err := m.after.Subscribe(bus); err != nil {
		return fmt.Errorf("workers: %w", err)
	}
	return nil
}

// RegisterWork registers the periodic history prune (history.PruneKind,
// every history.PruneInterval) and queues its item, and the after-action
// runs (afteraction.Kind), before the application starts the queue. Each
// prune queues the next, so the prune repeats.
func (m *Module) RegisterWork(ctx context.Context, queue *work.Queue) error {
	if queue == nil {
		return fmt.Errorf("workers: the history prune needs a work queue: %w", errNoQueue)
	}
	if m.after != nil {
		if err := queue.Handle(afteraction.Kind, m.after.Run); err != nil {
			return fmt.Errorf("workers: register the after-action runs: %w", err)
		}
	}
	l := m.deps.Limits
	pruner := &history.Pruner{Store: m.deps.Store, MaxAge: l.HistoryMaxAge, MaxEntries: l.HistoryMaxEntries}
	enqueue := func(ctx context.Context) error {
		if err := queue.Enqueue(ctx, history.PruneKind, pruneItem, nil); err != nil {
			return fmt.Errorf("queue the workers history prune: %w", err)
		}
		return nil
	}
	if err := queue.HandleEvery(history.PruneKind, history.PruneInterval, func(ctx context.Context, _ work.WorkItem) error {
		if _, err := pruner.Prune(ctx); err != nil {
			return err //nolint:wrapcheck // Prune names its own error
		}
		return enqueue(ctx)
	}); err != nil {
		return fmt.Errorf("workers: register the history prune: %w", err)
	}
	return enqueue(ctx)
}

// pruneItem is the key of the one history prune item.
const pruneItem = "prune"

// SetPlatformHandler binds the router a worker's platformHttp calls
// in-process. app builds the router after the modules, so it binds it
// before the server listens.
func (m *Module) SetPlatformHandler(h http.Handler) { m.contexts.SetPlatformHandler(h) }

// Contexts returns the runtime that builds each execution's context
// services (runctx.Runtime.Services), for the execution engine (EXE-01).
func (m *Module) Contexts() *runctx.Runtime { return m.contexts }

// Close stops the gate's index refresh, waits for the after-download
// queue writes, and stops the workers' fire-and-forget requests and
// closes their outbound clients.
func (m *Module) Close() {
	if m.sampler != nil {
		m.sampler.cancel()
		<-m.sampler.done
	}
	if m.gate != nil {
		m.gate.Stop()
	}
	if m.downloads != nil {
		m.downloads.Close()
	}
	m.contexts.Close()
}

// API returns the module's published contracts. Workers is bound only
// with a Sandbox and a work queue.
func (m *Module) API() workersapi.API {
	if m.after == nil || m.after.Queue == nil {
		return workersapi.API{}
	}
	return workersapi.API{Workers: m.after}
}

// Limits returns the limits the module runs workers with.
func (m *Module) Limits() workersapi.Limits { return m.deps.Limits }

// HTTP returns the module's partial strict server for the Workers spec.
func (m *Module) HTTP() *workershttp.WorkersAPI {
	api := &workershttp.WorkersAPI{Ready: m.Ready, Limits: m.deps.Limits, Definitions: m.definitions}
	if m.engine != nil {
		api.Runs = runs.New(runs.Deps{
			Store: m.deps.Store, Compiler: m.deps.Compiler, Engine: m.engine,
			HistoryEnabled: m.deps.Limits.HistoryEnabled,
		})
	}
	return api
}

// Ready reports whether the module can run workers: whether its store
// answers a one-row read of the definitions and its sandbox can run
// executions (not closing, and its helpers not failing to start).
func (m *Module) Ready(ctx context.Context) error {
	if _, err := m.deps.Store.Workers().List(ctx, port.WorkerFilter{Limit: 1}); err != nil {
		return fmt.Errorf("workers store: %w", err)
	}
	if m.deps.Sandbox != nil {
		if err := m.deps.Sandbox.Ready(ctx); err != nil {
			return fmt.Errorf("workers sandbox: %w", err)
		}
	}
	return nil
}

// Meters returns the provider shared by the module’s metric instruments.
func (m *Module) Meters() metric.MeterProvider { return m.deps.Meters }
