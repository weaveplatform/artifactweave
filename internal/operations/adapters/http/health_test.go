package operationshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

const healthInstanceID = "jfrt@5d0c9a3e-1b2f-4c6d-8e7f-0a1b2c3d4e5f"

// A service built only to reach the store probes it and remembers nothing.
func TestAccProbeWithoutMemory(t *testing.T) {
	db := inmem.New()
	if err := db.Instance().Init(context.Background(), instance.InstanceIdentity{
		InstanceID: healthInstanceID, ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	s := HealthAPI{deps: HealthDeps{Store: db}}
	id, err := s.probeDatabase(context.Background())
	if err != nil || id != healthInstanceID {
		t.Fatalf("probe: %q %v", id, err)
	}
	if got := s.lastInstanceID(); got != "" {
		t.Fatalf("remembered %q without a memory", got)
	}
}

// secretCause is what a failing driver might report: it names the database
// host and a password, which no probe answer may repeat.
var secretCause = errors.New("dial postgres://aw:s3cret@db.internal:5432/artifactweave: connection refused")

// failingStore reads the instance identity until fail holds an error, as a
// database that stopped answering does.
type failingStore struct {
	*inmem.Store
	fail atomic.Pointer[error]
}

func (s *failingStore) Instance() instance.InstanceStore {
	return failingInstance{s.Store.Instance(), s}
}

type failingInstance struct {
	instance.InstanceStore
	s *failingStore
}

func (i failingInstance) Get(ctx context.Context) (instance.InstanceIdentity, error) {
	if err := i.s.fail.Load(); err != nil {
		return instance.InstanceIdentity{}, *err
	}
	return i.InstanceStore.Get(ctx)
}

// failingBlobs fails Exists while fail holds an error.
type failingBlobs struct {
	blob.Store
	fail atomic.Pointer[error]
}

func (b *failingBlobs) Exists(ctx context.Context, sha string) (bool, error) {
	if err := b.fail.Load(); err != nil {
		return false, *err
	}
	return b.Store.Exists(ctx, sha)
}

type healthFixture struct {
	api      *HealthAPI
	db       *failingStore
	blobs    *failingBlobs
	draining *atomic.Bool
}

// newHealth builds the probes over an in-memory database, which holds an
// identity when identity is set, and a file blob store.
func newHealth(t *testing.T, identity bool) healthFixture {
	t.Helper()
	db := inmem.New()
	if identity {
		if err := db.Instance().Init(context.Background(), instance.InstanceIdentity{
			InstanceID: healthInstanceID, ProtocolVersion: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	files, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := healthFixture{db: &failingStore{Store: db}, blobs: &failingBlobs{Store: files}, draining: &atomic.Bool{}}
	f.api = NewHealth(HealthDeps{Draining: f.draining.Load, Store: f.db, Blobs: f.blobs})
	return f
}

func serve(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// probeAnswer is what a probe must answer: its status and body.
type probeAnswer struct {
	status int
	body   string
}

// sameBody compares a JSON body by value, since the envelope's keys have no
// fixed order, and any other body as text.
func sameBody(got, want string) bool {
	if !strings.HasPrefix(want, "{") {
		return got == want
	}
	var g, w any
	return json.Unmarshal([]byte(got), &g) == nil && json.Unmarshal([]byte(want), &w) == nil && cmp.Equal(g, w)
}

// answers runs each handler of one state and compares what it wrote.
func answers(t *testing.T, state string, want map[string]probeAnswer, handlers map[string]http.Handler) {
	t.Helper()
	for name, h := range handlers {
		got := serve(h, "/probe")
		w := want[name]
		if got.Code != w.status || !sameBody(got.Body.String(), w.body) {
			t.Errorf("%s: %s answered %d %q, want %d %q", state, name, got.Code, got.Body, w.status, w.body)
		}
		if strings.Contains(got.Body.String(), "s3cret") {
			t.Errorf("%s: %s repeats the store's error: %s", state, name, got.Body)
		}
	}
}

func TestUnitHealthProbes(t *testing.T) {
	const (
		ok      = `{"code":"OK"}`
		dbDown  = "The database is not available"
		binDown = "The binary store is not available"
		drain   = "The server is shutting down"
	)
	// Ping answers plain text and readiness the error envelope of the
	// request's profile. The router installs the profile per path, so the
	// Access envelope is proved by the route suite, not here.
	envelope := func(msg string) probeAnswer {
		return probeAnswer{500, `{"errors":[{"status":500,"message":"` + msg + `"}]}`}
	}
	text := func(msg string) probeAnswer { return probeAnswer{500, msg} }
	good := map[string]probeAnswer{
		"artifactory ping": {200, "OK"}, "access ping": {200, "OK"},
		"access readiness": {200, ok}, "router readiness": {200, ok},
	}
	for name, tc := range map[string]struct {
		setup func(*healthFixture)
		want  map[string]probeAnswer
	}{
		"healthy": {func(*healthFixture) {}, good},
		"draining": {
			func(f *healthFixture) { f.draining.Store(true) },
			map[string]probeAnswer{
				"artifactory ping": text(drain), "access ping": text(drain),
				"access readiness": envelope(drain), "router readiness": envelope(drain),
			},
		},
		"database down": {
			func(f *healthFixture) { f.db.fail.Store(&secretCause) },
			map[string]probeAnswer{
				"artifactory ping": text(dbDown), "access ping": text(dbDown),
				"access readiness": envelope(dbDown), "router readiness": envelope(dbDown),
			},
		},
		"binary store down": {
			func(f *healthFixture) { f.blobs.fail.Store(&secretCause) },
			map[string]probeAnswer{
				"artifactory ping": text(binDown), "access ping": {200, "OK"},
				"access readiness": {200, ok}, "router readiness": envelope(binDown),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHealth(t, true)
			tc.setup(&f)
			answers(t, name, tc.want, map[string]http.Handler{
				"artifactory ping": f.api.ArtifactoryPing(), "access ping": f.api.AccessPing(),
				"access readiness": f.api.AccessReadiness(), "router readiness": f.api.RouterReadiness(),
			})
			_, err := f.api.GetSystemReadiness(t.Context(), artgen.GetSystemReadinessRequestObject{})
			if want := tc.want["router readiness"]; (err != nil) != (want.status != 200) {
				t.Fatalf("%s: GetSystemReadiness error %v, router readiness answered %d", name, err, want.status)
			} else if err != nil {
				var e *apierror.Error
				if !errors.As(err, &e) || e.Status != http.StatusInternalServerError || strings.Contains(e.Message, "s3cret") {
					t.Fatalf("%s: GetSystemReadiness error %#v", name, err)
				}
			}
		})
	}

	t.Run("no store and no blobs", func(t *testing.T) {
		api := NewHealth(HealthDeps{})
		answers(t, "bare", good, map[string]http.Handler{
			"artifactory ping": api.ArtifactoryPing(), "access ping": api.AccessPing(),
			"access readiness": api.AccessReadiness(), "router readiness": api.RouterReadiness(),
		})
	})

	t.Run("liveness probes no store", func(t *testing.T) {
		f := newHealth(t, true)
		f.draining.Store(true)
		f.db.fail.Store(&secretCause)
		f.blobs.fail.Store(&secretCause)
		rec := serve(http.HandlerFunc(Liveness), "/probe")
		if rec.Code != 200 || rec.Body.String() != "{\"code\":\"OK\"}\n" || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("Liveness: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
		}
		res, err := f.api.GetSystemLiveness(t.Context(), artgen.GetSystemLivenessRequestObject{})
		if err != nil || res != (artgen.GetSystemLiveness200JSONResponse{Code: "OK"}) {
			t.Errorf("GetSystemLiveness: %v %v", res, err)
		}
	})

	t.Run("ping is plain text", func(t *testing.T) {
		rec := serve(NewHealth(HealthDeps{}).ArtifactoryPing(), "/probe")
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("Content-Type %q", got)
		}
	})
}

func TestUnitRouterHealth(t *testing.T) {
	// body is the router health document whose jfrt and jfac entries have
	// the given states and messages; the router is UNHEALTHY_PEER unless
	// both are healthy.
	body := func(id, rtState, rtMessage, acState, acMessage string) string {
		uuid := strings.TrimPrefix(id, "jfrt@")
		router, node := `"state":"HEALTHY"`, nodeID()
		if rtState != stateHealthy || acState != stateHealthy {
			router = `"state":"UNHEALTHY_PEER"`
		}
		return `{"router":{"node_id":"` + node + `",` + router + `,"message":"OK"},"services":[` +
			`{"service_id":"jfrt@` + uuid + `","node_id":"` + node + `","state":"` + rtState + `","message":"` + rtMessage + `"},` +
			`{"service_id":"jfac@` + uuid + `","node_id":"` + node + `","state":"` + acState + `","message":"` + acMessage + `"}]}`
	}
	const (
		dbDown  = "The database is not available"
		binDown = "The binary store is not available"
	)
	check := func(t *testing.T, api *HealthAPI, status int, want string) {
		t.Helper()
		rec := serve(http.HandlerFunc(api.RouterHealth), "/router/api/v1/system/health")
		if rec.Code != status {
			t.Errorf("status %d, want %d: %s", rec.Code, status, rec.Body)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type %q", got)
		}
		var w, g any
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		if diff := cmp.Diff(w, g); diff != "" {
			t.Errorf("body (-want +got):\n%s", diff)
		}
		if strings.Contains(rec.Body.String(), "s3cret") {
			t.Errorf("the answer repeats the store's error: %s", rec.Body)
		}
	}

	t.Run("healthy", func(t *testing.T) {
		f := newHealth(t, true)
		check(t, f.api, 200, body(healthInstanceID, stateHealthy, "OK", stateHealthy, "OK"))
	})
	t.Run("draining stays healthy", func(t *testing.T) {
		f := newHealth(t, true)
		f.draining.Store(true)
		check(t, f.api, 200, body(healthInstanceID, stateHealthy, "OK", stateHealthy, "OK"))
	})
	t.Run("database down names the services by the id read before", func(t *testing.T) {
		f := newHealth(t, true)
		check(t, f.api, 200, body(healthInstanceID, stateHealthy, "OK", stateHealthy, "OK"))
		f.db.fail.Store(&secretCause)
		check(t, f.api, 503, body(healthInstanceID, stateUnhealthy, dbDown, stateUnhealthy, dbDown))
	})
	t.Run("binary store down", func(t *testing.T) {
		f := newHealth(t, true)
		f.blobs.fail.Store(&secretCause)
		check(t, f.api, 503, body(healthInstanceID, stateUnhealthy, binDown, stateHealthy, "OK"))
	})
	t.Run("no identity", func(t *testing.T) {
		f := newHealth(t, false)
		check(t, f.api, 200, body("", stateHealthy, "OK", stateHealthy, "OK"))
		f.db.fail.Store(&secretCause)
		check(t, f.api, 503, body("", stateUnhealthy, dbDown, stateUnhealthy, dbDown))
	})
	t.Run("no store and no blobs", func(t *testing.T) {
		check(t, NewHealth(HealthDeps{}), 200, body("", stateHealthy, "OK", stateHealthy, "OK"))
	})
}

func TestUnitHealthRequest(t *testing.T) {
	probes := []string{
		"/artifactory/api/system/ping",
		"/artifactory/api/v1/system/readiness",
		"/artifactory/api/v1/system/liveness",
		"/access/api/v1/system/ping",
		"/access/api/v1/system/readiness",
		"/access/api/v1/system/liveness",
		"/router/api/v1/system/health",
		"/router/api/v1/system/readiness",
		"/router/api/v1/system/liveness",
		"/worker/api/v1/system/readiness",
		"/worker/api/v1/system/liveness",
	}
	for _, p := range probes {
		if !HealthRequest(httptest.NewRequest(http.MethodGet, p, nil)) {
			t.Errorf("GET %s is not a health request", p)
		}
		if HealthRequest(httptest.NewRequest(http.MethodPost, p, nil)) {
			t.Errorf("POST %s is a health request", p)
		}
	}
	for _, p := range []string{"/artifactory/api/system/version", "/artifactory/api/system/ping/x", "/"} {
		if HealthRequest(httptest.NewRequest(http.MethodGet, p, nil)) {
			t.Errorf("GET %s is a health request", p)
		}
	}
}

// The routes that answer without credentials are the six probes
// Artifactory's and the router's, each a GET of a path HealthRequest lets
// pass, and a caller cannot change the set by editing the map it gets.
func TestUnitHealthPublicRoutes(t *testing.T) {
	routes := HealthPublicRoutes()
	if len(routes) != 6 {
		t.Fatalf("%d public routes: %v", len(routes), routes)
	}
	for route := range routes {
		method, path, _ := strings.Cut(route, " ")
		if !HealthRequest(httptest.NewRequest(method, path, nil)) {
			t.Errorf("%s is public but not a health request", route)
		}
	}
	delete(routes, "GET /artifactory/api/system/ping")
	if !HealthPublicRoutes()["GET /artifactory/api/system/ping"] {
		t.Error("editing the returned map changed the routes")
	}
}

// probeError reports the reason with its cause and unwraps to the cause.
func TestUnitProbeError(t *testing.T) {
	err := &probeError{reason: reasonDatabase, cause: secretCause}
	if got, want := err.Error(), reasonDatabase+": "+secretCause.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, secretCause) {
		t.Error("probeError does not unwrap to its cause")
	}
}
