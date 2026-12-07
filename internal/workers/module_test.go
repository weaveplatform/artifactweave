package workers

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// nothingStore is a Store whose every call panics, because its embedded
// Store is nil: New over it succeeding shows construction does no I/O.
type nothingStore struct{ Store }

// compiler is the module's production compiler, which the app passes.
var compiler = sandbox.NewTranspiler(0)

func TestUnitNewRefusesNilStoreAndDoesNoIO(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, errNoStore) {
		t.Fatalf("New without a store = %v", err)
	}
	if _, err := New(Deps{Store: nothingStore{}}); !errors.Is(err, errNoCompiler) {
		t.Fatalf("New without a compiler = %v", err)
	}
	m, err := New(Deps{Store: nothingStore{}, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.API()
	if h := m.HTTP(); h.Ready == nil || h.Definitions == nil {
		t.Fatal("the module's HTTP part answers 501")
	}
}

// TestUnitSaveCompiles: the module's definitions compile with the compiler
// it was given, so a source that does not compile is refused with 400.
func TestUnitSaveCompiles(t *testing.T) {
	m, err := New(Deps{Store: inmem.New(), Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	body := func(source string) *workergen.WorkerCreateRequest {
		return &workergen.WorkerCreateRequest{
			Key: "w", Action: "AFTER_BUILD_INFO_SAVE", Enabled: true, SourceCode: source,
		}
	}
	_, err = m.HTTP().CreateWorker(ctx, workergen.CreateWorkerRequestObject{Body: body("export default async (")})
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusBadRequest {
		t.Fatalf("uncompilable source = %v, want 400", err)
	}
	if _, err := m.HTTP().CreateWorker(ctx, workergen.CreateWorkerRequestObject{
		Body: body("export default async () => ({ message: 'ok' });"),
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUnitNewDefaultsLimits: zero limits take the defaults, and set ones are
// kept and reach the options document's source limit.
func TestUnitNewDefaultsLimits(t *testing.T) {
	m, err := New(Deps{Store: nothingStore{}, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Limits(); got.MaxCallDepth != workersapi.DefaultMaxCallDepth || got.Hosts < 1 {
		t.Fatalf("default limits %+v", got)
	}
	limits := workersapi.DefaultLimits()
	limits.SourceLimit = 10
	m, err = New(Deps{Store: nothingStore{}, Compiler: compiler, Limits: limits})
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
	m, err := New(Deps{Store: db, Compiler: compiler})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(t.Context()); err != nil {
		t.Fatalf("Ready = %v", err)
	}
	m, err = New(Deps{Store: failingStore{db}, Compiler: compiler})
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
	// A sandbox that cannot run executions makes the module unready too.
	pool := sandbox.NewPool(sandbox.PoolOptions{})
	m, err = New(Deps{Store: db, Compiler: compiler, Sandbox: pool})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(t.Context()); err != nil {
		t.Fatalf("Ready with an idle sandbox = %v", err)
	}
	if err := pool.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(t.Context()); err == nil {
		t.Fatal("Ready with a closed sandbox = nil")
	}
}

// TestUnitContextsWiring: the module builds the context runtime from its
// Deps, refuses a base URL or allow-list entry it cannot use, and binds the
// platform handler late.
func TestUnitContextsWiring(t *testing.T) {
	if _, err := New(Deps{Store: nothingStore{}, Compiler: compiler, BaseURL: "reg.example"}); err == nil {
		t.Fatal("a base URL without a scheme was accepted")
	}
	bad := workersapi.DefaultLimits()
	bad.HTTPAllowList = []string{"https://h/path"}
	if _, err := New(Deps{Store: nothingStore{}, Compiler: compiler, Limits: bad}); err == nil {
		t.Fatal("an allow-list entry with a path was accepted")
	}
	m, err := New(Deps{Store: nothingStore{}, Compiler: compiler, BaseURL: "https://reg.example"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.Contexts().BaseURL() != "https://reg.example" {
		t.Fatalf("baseUrl = %q", m.Contexts().BaseURL())
	}
	called := false
	m.SetPlatformHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	s := m.Contexts().Services(runctx.Execution{Worker: wmodel.Worker{Key: "w"}, Test: true})
	// The handler is bound, so the call gets as far as the token, which
	// this module cannot issue without Tokens.
	_, err = s.Call(t.Context(), runctx.ServicePlatform, "request", []byte(`["GET","/x"]`))
	if err == nil || err.Error() != runctx.MsgTokenUnavailable || called {
		t.Fatalf("platformHttp without tokens: %v, handler called %v", err, called)
	}
}
