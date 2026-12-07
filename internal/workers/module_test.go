package workers

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// nothingStore is a Store whose every call panics, because its embedded
// Store is nil: New over it succeeding shows construction does no I/O.
type nothingStore struct{ Store }

func TestUnitNewRefusesNilStoreAndDoesNoIO(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, errNoStore) {
		t.Fatalf("New without a store = %v", err)
	}
	m, err := New(Deps{Store: nothingStore{}})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.API()
	if m.HTTP().Ready == nil {
		t.Fatal("the module's HTTP part answers 501")
	}
}

// TestUnitNewDefaultsLimits: zero limits take the defaults, and set ones are
// kept and reach the options document's source limit.
func TestUnitNewDefaultsLimits(t *testing.T) {
	m, err := New(Deps{Store: nothingStore{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Limits(); got.MaxCallDepth != workersapi.DefaultMaxCallDepth || got.Hosts < 1 {
		t.Fatalf("default limits %+v", got)
	}
	limits := workersapi.DefaultLimits()
	limits.SourceLimit = 10
	m, err = New(Deps{Store: nothingStore{}, Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	if m.HTTP().Limits.SourceLimit != 10 {
		t.Fatalf("limits %+v", m.HTTP().Limits)
	}
}

// failingStore answers every definition list with errDown.
type failingStore struct{ *inmem.Store }

type failingWorkers struct{ port.WorkerStore }

var errDown = errors.New("database unavailable")

func (failingStore) Workers() port.WorkerStore { return failingWorkers{} }

func (failingWorkers) List(context.Context, port.WorkerFilter) ([]wmodel.Worker, error) {
	return nil, errDown
}

// TestUnitReady: the module is ready while its store answers, and the
// readiness probe answers 503 once it does not.
func TestUnitReady(t *testing.T) {
	db := inmem.New()
	m, err := New(Deps{Store: db})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(t.Context()); err != nil {
		t.Fatalf("Ready = %v", err)
	}
	m, err = New(Deps{Store: failingStore{db}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(t.Context()); !errors.Is(err, errDown) {
		t.Fatalf("Ready over a failing store = %v", err)
	}
	_, err = m.HTTP().CheckWorkersReadiness(t.Context(), workergen.CheckWorkersReadinessRequestObject{})
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusServiceUnavailable {
		t.Fatalf("readiness = %v, want 503", err)
	}
}
