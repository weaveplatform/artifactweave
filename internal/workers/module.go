package workers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	workershttp "github.com/weaveplatform/artifactweave/internal/workers/adapters/http"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Store is the workers metadata: definitions, state, secrets and executions.
type Store interface {
	port.Store
}

// Deps supplies the module's store, compiler, the access module's
// authorizer and projects, the workers.* limits and a logger.
type Deps struct {
	Store Store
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
	// workersapi.DefaultLimits when zero.
	Limits workersapi.Limits
	// Sandbox runs worker programs: internal/app passes the worker-host
	// pool built from Limits, and closes it at shutdown. Nil until a
	// caller needs one; Ready then checks only the store.
	Sandbox port.Sandbox
	Log     *slog.Logger
}

var (
	errNoStore    = errors.New("workers: Deps.Store is required")
	errNoCompiler = errors.New("workers: Deps.Compiler is required")
)

// Module owns workers: their catalogue, definitions and executions.
// Construction does no I/O and starts no goroutine.
type Module struct {
	deps        Deps
	definitions *definitions.Service
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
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
	defs := definitions.New(definitions.Deps{Store: d.Store, Compiler: d.Compiler, Projects: d.Projects})
	return &Module{deps: d, definitions: defs}, nil
}

// API returns the module's published contracts.
func (m *Module) API() workersapi.API { return workersapi.API{} }

// Limits returns the limits the module runs workers with.
func (m *Module) Limits() workersapi.Limits { return m.deps.Limits }

// HTTP returns the module's partial strict server for the Workers spec.
func (m *Module) HTTP() *workershttp.WorkersAPI {
	return &workershttp.WorkersAPI{Ready: m.Ready, Limits: m.deps.Limits, Definitions: m.definitions}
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
