package operationshttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// HealthDeps is what the health probes need, which the composition root
// supplies.
type HealthDeps struct {
	// Draining reports whether the server has received a stop signal.
	// Nil leaves readiness and ping dependent only on the stores.
	Draining func() bool
	// Store holds the instance identity, which the probes read to show the
	// database answers. Nil leaves the probes nothing to probe, as a router
	// built to test routing alone has none. The router's store is an
	// interface, so a nil one converts to a nil Store; a typed nil pointer
	// would not.
	Store instance.Store
	// Blobs is the hot binary store, which Artifactory's probes ask for one
	// blob; nil skips that probe.
	Blobs blob.Store
}

// HealthAPI implements the artifactory spec's readiness and liveness
// operations and serves the ping, Access and router probes and router
// health the router mounts beside them (decision 0016).
type HealthAPI struct {
	deps HealthDeps
	// instanceID holds the instance id the database last gave the health
	// probes; nil, in values built only to reach the store, keeps none.
	instanceID *atomic.Pointer[string]
}

// NewHealth returns the health probes over d. They remember the
// instance id the probes last read, so router health still names the
// services by it while the database is down.
func NewHealth(d HealthDeps) *HealthAPI {
	return &HealthAPI{deps: d, instanceID: new(atomic.Pointer[string])}
}

// GetSystemReadiness answers OK while the database and the binary store
// answer, and 500 with the reason otherwise (getreadinessprobe.md:
// "Returns HTTP error code with reason if not working properly").
func (s HealthAPI) GetSystemReadiness(
	ctx context.Context,
	_ artgen.GetSystemReadinessRequestObject,
) (artgen.GetSystemReadinessResponseObject, error) {
	if err := s.probeArtifactory(ctx); err != nil {
		return nil, s.probeFailed(ctx, err)
	}
	return artgen.GetSystemReadiness200JSONResponse{Code: "OK"}, nil
}

// GetSystemLiveness answers OK while the process serves requests. It
// probes neither store: an orchestrator restarts a container whose
// liveness fails, and a restart brings back no database or bucket.
func (HealthAPI) GetSystemLiveness(
	context.Context,
	artgen.GetSystemLivenessRequestObject,
) (artgen.GetSystemLivenessResponseObject, error) {
	return artgen.GetSystemLiveness200JSONResponse{Code: "OK"}, nil
}

// Hand-written system routes. They are plain text or body sinks that a strict
// JSON server cannot express well, and the spec marks them x-handwritten.

// probeFunc probes the stores one service needs.
type probeFunc func(HealthAPI, context.Context) *probeError

// ping answers the plain text OK while probe passes, and 500 with the
// reason as plain text otherwise, as the 6.20 PingResource answers a failed
// storage or Access check. Artifactory's ping probes the database and the
// binary store, Access's the database alone.
func (s HealthAPI) ping(probe probeFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := probe(s, r.Context()); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, s.probeFailed(r.Context(), err).Message)
			return
		}
		_, _ = io.WriteString(w, "OK")
	}
}

// readiness answers the router's and Access's readiness probes as
// Artifactory's readiness answers: {"code":"OK"} while probe passes, and 500
// with the reason in the path's error envelope otherwise.
func (s HealthAPI) readiness(probe probeFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := probe(s, r.Context()); err != nil {
			apierror.Write(w, httpkit.ErrorProfile(r), s.probeFailed(r.Context(), err))
			return
		}
		Liveness(w, r)
	}
}

// ArtifactoryPing returns the handler of GET /artifactory/api/system/ping,
// which probes the database and the binary store.
func (s HealthAPI) ArtifactoryPing() http.HandlerFunc {
	return s.ping(HealthAPI.probeArtifactory)
}

// AccessPing returns the handler of GET /access/api/v1/system/ping, which
// probes the database alone.
func (s HealthAPI) AccessPing() http.HandlerFunc { return s.ping(HealthAPI.probeAccess) }

// AccessReadiness returns the handler of GET /access/api/v1/system/readiness,
// which probes the database alone.
func (s HealthAPI) AccessReadiness() http.HandlerFunc {
	return s.readiness(HealthAPI.probeAccess)
}

// RouterReadiness returns the handler of GET /router/api/v1/system/readiness.
// The router is ready when the services behind it are, so it probes what
// Artifactory needs, which covers what Access needs.
func (s HealthAPI) RouterReadiness() http.HandlerFunc {
	return s.readiness(HealthAPI.probeArtifactory)
}

// Liveness answers the router's and Access's liveness probes. They probe no
// store, for the reason GetSystemLiveness gives.
func Liveness(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"code":"OK"}`+"\n")
}

// healthPublicRoutes answer without credentials even when anonymous access
// is off: the Artifactory and router probes clients make before they
// authenticate (research 05). Access lists its own three probes.
var healthPublicRoutes = map[string]bool{
	"GET /artifactory/api/system/ping":         true,
	"GET /artifactory/api/v1/system/readiness": true,
	"GET /artifactory/api/v1/system/liveness":  true,
	"GET /router/api/v1/system/health":         true,
	"GET /router/api/v1/system/readiness":      true,
	"GET /router/api/v1/system/liveness":       true,
}

// HealthPublicRoutes returns "METHOD path" of the probe routes that answer
// without credentials while anonymous access is off (healthPublicRoutes),
// in a new map, which the router merges with the other modules' public
// routes.
func HealthPublicRoutes() map[string]bool { return maps.Clone(healthPublicRoutes) }

// HealthRequest reports whether r is a GET of one of Artifactory's,
// Access's, the router's or the Workers service's probes. The router lets those pass every request
// limit and the API restriction check, so that a busy or restricted server
// still answers its health checks.
func HealthRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	switch r.URL.EscapedPath() {
	case "/artifactory/api/system/ping",
		"/artifactory/api/v1/system/readiness",
		"/artifactory/api/v1/system/liveness",
		"/access/api/v1/system/ping",
		"/access/api/v1/system/readiness",
		"/access/api/v1/system/liveness",
		"/router/api/v1/system/health",
		"/router/api/v1/system/readiness",
		"/router/api/v1/system/liveness",
		"/worker/api/v1/system/readiness",
		"/worker/api/v1/system/liveness":
		return true
	}
	return false
}

// Router health states. A service whose probe fails is UNHEALTHY, and the
// router, which works itself, is UNHEALTHY_PEER while any of its services
// is not healthy.
const (
	stateHealthy       = "HEALTHY"
	stateUnhealthy     = "UNHEALTHY"
	stateUnhealthyPeer = "UNHEALTHY_PEER"
	healthyMessage     = "OK"
)

// healthEntry is the router's or one service's entry in the router health
// document; the router's has no service_id.
type healthEntry struct {
	ServiceID string `json:"service_id,omitempty"`
	NodeID    string `json:"node_id"`
	State     string `json:"state"`
	Message   string `json:"message"`
}

// RouterHealth answers the JFrog router's aggregate health document: 200
// while both services are healthy, 503 otherwise. One process is the
// router and both services, so all three share a node. Access (jfac) needs
// the database; Artifactory (jfrt) needs the database and the binary store.
func (s HealthAPI) RouterHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	node := nodeID()
	router := healthEntry{NodeID: node, State: stateHealthy, Message: healthyMessage}
	rt, ac := router, router
	id, err := s.probeDatabase(ctx)
	if err != nil {
		ac.State, ac.Message = stateUnhealthy, s.probeFailed(ctx, err).Message
		rt.State, rt.Message = ac.State, ac.Message
	} else if err := s.probeBinaries(ctx); err != nil {
		rt.State, rt.Message = stateUnhealthy, s.probeFailed(ctx, err).Message
	}
	if id == "" {
		id = s.lastInstanceID()
	}
	// The token issuer derives jfac@ from the same id (decision 0005), so
	// both services carry the instance's UUID.
	uuid := strings.TrimPrefix(id, "jfrt@")
	rt.ServiceID, ac.ServiceID = "jfrt@"+uuid, "jfac@"+uuid
	status := http.StatusOK
	if rt.State != stateHealthy || ac.State != stateHealthy {
		router.State, status = stateUnhealthyPeer, http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Router   healthEntry   `json:"router"`
		Services []healthEntry `json:"services"`
	}{router, []healthEntry{rt, ac}})
}

// nodeID names this process's node in the router health document: its
// host name, the id a node gets when none is configured.
var nodeID = sync.OnceValue(func() string {
	host, _ := os.Hostname()
	return host
})

// probeTimeout bounds one probe of a store. Orchestrators count a probe
// failed after a second or so; without a bound a database that stopped
// answering would leave a blocked request behind every probe.
const probeTimeout = 5 * time.Second

// probeDigest is the SHA-256 of empty content. The binary store probe asks
// whether the store holds it only to make the store answer; either answer
// shows the store is reachable with the configured credentials.
const probeDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// The reasons a failed probe gives. Each names the part that failed and
// nothing more: the probes answer without credentials, and a store's own
// error can carry a database host and user, a file path or a bucket name.
// The cause itself goes to the access log (probeFailed).
const (
	reasonDatabase    = "The database is not available"
	reasonBinaryStore = "The binary store is not available"
	reasonDraining    = "The server is shutting down"
)

var errDraining = errors.New("stop signal received")

// probeError is a failed probe: the reason a caller is told and the cause
// only the log sees.
type probeError struct {
	reason string
	cause  error
}

func (e *probeError) Error() string { return e.reason + ": " + e.cause.Error() }
func (e *probeError) Unwrap() error { return e.cause }

// probeFailed leaves err's cause for the access log and returns the 500 a
// caller gets, which carries the reason alone.
func (HealthAPI) probeFailed(ctx context.Context, err *probeError) *apierror.Error {
	httpkit.NoteCause(ctx, err)
	return apierror.New(http.StatusInternalServerError, err.reason)
}

// probeArtifactory probes what Artifactory needs: the database, then the
// binary store.
func (s HealthAPI) probeArtifactory(ctx context.Context) *probeError {
	if s.deps.Draining != nil && s.deps.Draining() {
		return &probeError{reason: reasonDraining, cause: errDraining}
	}
	if _, err := s.probeDatabase(ctx); err != nil {
		return err
	}
	return s.probeBinaries(ctx)
}

// probeAccess probes what Access needs: the database.
func (s HealthAPI) probeAccess(ctx context.Context) *probeError {
	if s.deps.Draining != nil && s.deps.Draining() {
		return &probeError{reason: reasonDraining, cause: errDraining}
	}
	_, err := s.probeDatabase(ctx)
	return err
}

// probeDatabase reads the instance identity, which every token and peer
// call relies on, and returns its id. A store without one has still
// answered. A handler built without a store, as only tests build one, has
// nothing to probe.
func (s HealthAPI) probeDatabase(ctx context.Context) (string, *probeError) {
	if s.deps.Store == nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	id, err := s.deps.Store.Instance().Get(ctx)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "", nil
	case err != nil:
		return "", &probeError{reason: reasonDatabase, cause: err}
	}
	if s.instanceID != nil {
		s.instanceID.Store(&id.InstanceID)
	}
	return id.InstanceID, nil
}

// probeBinaries asks the hot binary store for one blob.
func (s HealthAPI) probeBinaries(ctx context.Context) *probeError {
	if s.deps.Blobs == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if _, err := s.deps.Blobs.Exists(ctx, probeDigest); err != nil {
		return &probeError{reason: reasonBinaryStore, cause: err}
	}
	return nil
}

// lastInstanceID is the id the database last gave a probe, or "" before it
// has given one. The id never changes once created, so router health
// names the services by it while the database is down.
func (s HealthAPI) lastInstanceID() string {
	if s.instanceID == nil {
		return ""
	}
	if id := s.instanceID.Load(); id != nil {
		return *id
	}
	return ""
}
