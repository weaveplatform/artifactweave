package configurationhttp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"

	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// versionMediaType is the vendor type Artifactory advertises for the version
// document; clients that send it in Accept get it back.
const versionMediaType = "application/vnd.org.jfrog.artifactory.system.Version+json"

// Deps is what the system handlers need, which the composition root
// supplies.
type Deps struct {
	// Store holds the instance identity, which the service id reports. Nil
	// answers the descriptor PATCH 501, as a router built to test routing
	// alone answers. The router's store is an interface, so a nil one
	// converts to a nil Store; a typed nil pointer would not.
	Store instance.Store
	// CompatVersion is the Artifactory version GetSystemVersion reports
	// (decision 0005).
	CompatVersion string
	// Revision is the build revision GetSystemVersion reports.
	Revision string
	// BaseURL is the configured base URL, whose host the reverse proxy
	// configuration names; empty means the base URL of each request.
	BaseURL string
	// Settings holds docker.subdomain_match, which picks the Docker access
	// method the reverse proxy configuration names.
	Settings configapi.Settings
	// Configuration parses and applies the YAML descriptor the PATCH sends.
	Configuration configapi.API
	// Logger receives the handlers' internal errors; nil means slog.Default.
	Logger *slog.Logger
}

// SystemAPI implements the artifactory spec's system operations (version,
// license and service id) and the reverse proxy configuration, and serves
// the telemetry sinks and the descriptor PATCH the router mounts beside
// them. The compatibility version drives client behaviour (decision 0005),
// so it is configuration, not the build version.
type SystemAPI struct{ deps Deps }

// New returns the system handlers over d.
func New(d Deps) *SystemAPI { return &SystemAPI{deps: d} }

// internalError logs err and returns a 500 that names nothing internal.
func (s SystemAPI) internalError(ctx context.Context, op string, err error) error {
	s.log().ErrorContext(ctx, op, "request_id", httpkit.RequestIDFrom(ctx), "error", err)
	return apierror.New(http.StatusInternalServerError, "internal error")
}

// log is the configured logger, or slog's default for values built
// without one in tests.
func (s SystemAPI) log() *slog.Logger {
	if s.deps.Logger == nil {
		return slog.Default()
	}
	return s.deps.Logger
}

// content returns the store. A router built without one (tests of the
// routing alone) answers like an unimplemented operation, as the item
// kit's Content does for the artifacts routes.
func (s SystemAPI) content() (instance.Store, error) {
	if s.deps.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	return s.deps.Store, nil
}

// GetSystemVersion reports the compatibility version as Artifactory's
// version, with the build revision and no add-ons, in the vendor type when
// Accept names it (versionMediaType) and as JSON otherwise. The router
// decides who may call it: Artifactory requires a user (RTFACT-26414).
func (s SystemAPI) GetSystemVersion(
	_ context.Context,
	req artgen.GetSystemVersionRequestObject,
) (artgen.GetSystemVersionResponseObject, error) {
	license := "artifactweave"
	body := artgen.SystemVersion{
		Version:  s.deps.CompatVersion,
		Revision: s.deps.Revision,
		Addons:   []string{},
		License:  &license,
	}
	if req.Params.Accept != nil && strings.Contains(*req.Params.Accept, versionMediaType) {
		return artgen.GetSystemVersion200ApplicationVndOrgJfrogArtifactorySystemVersionPlusJSONResponse(
			body,
		), nil
	}
	return artgen.GetSystemVersion200JSONResponse(body), nil
}

// GetSystemLicense answers administrators only, as documented
// (getlicenseinfo.json).
func (SystemAPI) GetSystemLicense(
	ctx context.Context,
	_ artgen.GetSystemLicenseRequestObject,
) (artgen.GetSystemLicenseResponseObject, error) {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	return artgen.GetSystemLicense200JSONResponse{
		Type:         "artifactweave",
		ValidThrough: "never",
		LicensedTo:   "artifactweave",
	}, nil
}

// GetServiceId answers everyone, without credentials and while anonymous
// access is off too (systemPublicRoutes), with the stored instance id and
// nothing else, as captured on JFrog 7.184.0, whatever its reference says
// (getserviceid-1.md names an administrator). The id is no secret: the token
// service derives its jfac@ issuer from the same record, so every access
// token carries it. The jfrt@<id>:admin scope jf rt atc --grant-admin builds
// from this body names this instance, and only an administrator is issued a
// token with it.
func (s SystemAPI) GetServiceId(
	ctx context.Context,
	_ artgen.GetServiceIdRequestObject,
) (artgen.GetServiceIdResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	id, err := st.Instance().Get(ctx)
	if err != nil {
		return nil, s.internalError(ctx, "instance identity", err)
	}
	// The body is the bare id, without a trailing newline: jf rt atc
	// appends ":admin" to it as read, so a newline would split the scope.
	return artgen.GetServiceId200TextResponse(id.InstanceID), nil
}

// SinkBodyLimit bounds the telemetry sinks' bodies. The sinks answer
// without credentials, so without a bound anyone could hold a connection
// open for as long as they kept sending (#431). The reports the JFrog CLI
// and the Terraform providers post are well under a kilobyte; 1 MiB leaves
// ample room for a larger one without letting the read run on.
const SinkBodyLimit = 1 << 20

// SinkHandler drains and discards telemetry posted by the JFrog CLI and the
// Terraform providers (usage reports, jfconnect metrics). It runs behind
// middleware.BodyLimit(SinkBodyLimit). Reading a body within the limit to EOF lets the
// connection be reused; a body without a declared length that runs past the
// limit stops the read there and answers 413, as middleware.BodyLimit answers a
// declared one, and the server then closes the connection rather than
// drain the rest.
func SinkHandler(w http.ResponseWriter, r *http.Request) {
	_, err := io.Copy(io.Discard, r.Body)
	var timeout *middleware.BodyTimeoutError
	if errors.As(err, &timeout) {
		httpkit.WriteErr(w, r, timeout)
		return
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierror.Write(w, httpkit.ErrorProfile(r), middleware.BodyTooLarge(tooLarge.Limit))
		return
	}
	w.WriteHeader(http.StatusOK)
}

// systemPublicRoutes answer without credentials even when anonymous access
// is off: the telemetry sinks every jf command posts to (research 05) and
// the service id (GetServiceId). The probes' routes are the operations module's (operationshttp.HealthPublicRoutes).
//
// GET /artifactory/api/system/version is deliberately absent: Artifactory
// requires a valid user for it and has refused anonymous callers since
// 7.35.1 (RTFACT-26414), so it answers as any other route does, anonymous
// only while anonymous access is on (research 01). The JFrog CLI and the
// Terraform providers send their credentials with it; the CLI's usage
// report, which sends none when none are configured, only logs the 401.
var systemPublicRoutes = map[string]bool{
	"GET /artifactory/api/system/service_id":        true,
	"POST /artifactory/api/system/usage":            true,
	"POST /jfconnect/api/v1/backoffice/metrics/log": true,
}

// PublicRoutes returns "METHOD path" of the system routes that answer
// without credentials while anonymous access is off (systemPublicRoutes),
// in a new map, which the router merges with the other modules' public
// routes.
func PublicRoutes() map[string]bool { return maps.Clone(systemPublicRoutes) }
