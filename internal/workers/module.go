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
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Store is the workers metadata: definitions, state, secrets and executions.
type Store interface {
	port.Store
}

// Deps supplies the module's store, the access module's authorizer, the
// workers.* limits and a logger.
type Deps struct {
	Store Store
	// Authorizer is the access module's permission check. API-02's
	// operations authorise through the request's Decider; the worker
	// operations of API-03 onwards use it.
	Authorizer accessapi.Authorizer
	// Limits are the workers.* settings (config.WorkerLimits);
	// workersapi.DefaultLimits when zero.
	Limits workersapi.Limits
	Log    *slog.Logger
}

var errNoStore = errors.New("workers: Deps.Store is required")

// Module owns workers: their catalogue, definitions and executions.
// Construction does no I/O and starts no goroutine.
type Module struct {
	deps Deps
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if reflect.ValueOf(d.Limits).IsZero() {
		d.Limits = workersapi.DefaultLimits()
	}
	return &Module{deps: d}, nil
}

// API returns the module's published contracts.
func (m *Module) API() workersapi.API { return workersapi.API{} }

// Limits returns the limits the module runs workers with.
func (m *Module) Limits() workersapi.Limits { return m.deps.Limits }

// HTTP returns the module's partial strict server for the Workers spec.
func (m *Module) HTTP() *workershttp.WorkersAPI {
	return &workershttp.WorkersAPI{Ready: m.Ready, Limits: m.deps.Limits}
}

// Ready reports whether the module can run workers: whether its store
// answers a one-row read of the definitions. Executions arrive with RT-02
// and EXE-01, whose host pool will join the check.
func (m *Module) Ready(ctx context.Context) error {
	if _, err := m.deps.Store.Workers().List(ctx, port.WorkerFilter{Limit: 1}); err != nil {
		return fmt.Errorf("workers store: %w", err)
	}
	return nil
}
