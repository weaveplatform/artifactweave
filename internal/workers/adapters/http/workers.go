package workershttp

import (
	"context"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

// The probe paths, which authentication skips (ProbeRequest).
const (
	livenessPath  = "/worker/api/v1/system/liveness"
	readinessPath = "/worker/api/v1/system/readiness"
)

// The options document's minimum version is the pinned client's
// testdata/options.json [J], as are the version bounds (model.MaxVersion*);
// the flags are what this server offers [I]: no tutorial or feedback, an
// execution history, and plain source accepted as well as base64:.
const minVersionForProjects = "7.95.0"

// WorkersAPI is the workers module's part of the Workers spec's strict server.
// Its zero value, which a router built without the module mounts, answers 501
// for every operation it holds.
type WorkersAPI struct {
	// Draining reports a stop signal before readiness queries the module.
	// Nil means the server never drains.
	Draining func() bool
	// Ready reports whether the module can serve: nil when it can, and the
	// reason otherwise. Nil marks the zero value.
	Ready func(context.Context) error
	// Limits are the workers.* settings; the options document reports the
	// source limit.
	Limits workersapi.Limits
	// Definitions serves the seven worker operations; nil answers them 501.
	Definitions *definitions.Service
	// Runs serves execute, rerun, the three tests and the execution
	// history; nil, as without a sandbox, answers them 501.
	Runs *runs.Service
}

func (s WorkersAPI) served() error {
	if s.Ready == nil {
		return apierror.ErrNotImplemented
	}
	return nil
}

// ProbeRequest reports whether r is a GET of one of the two probes, which
// the router's authentication skips, as it never runs for Access's and the
// router's own probes: a load balancer polls them without credentials, and
// a public route would still read the anonymous-access setting from the
// store, so readiness would answer 500 rather than 503 once the store is
// down.
func ProbeRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == livenessPath || r.URL.Path == readinessPath)
}

// CheckWorkersLiveness answers OK while the process serves requests. The
// Workers service is part of the one process, so it is alive when the
// process is; no credentials are read.
func (s WorkersAPI) CheckWorkersLiveness(
	_ context.Context,
	_ workergen.CheckWorkersLivenessRequestObject,
) (workergen.CheckWorkersLivenessResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	return workergen.CheckWorkersLiveness200TextResponse("OK"), nil
}

// CheckWorkersReadiness answers OK while the module can run workers, and 503
// naming no internal detail otherwise [I]: the cause goes to the access log.
func (s WorkersAPI) CheckWorkersReadiness(
	ctx context.Context,
	_ workergen.CheckWorkersReadinessRequestObject,
) (workergen.CheckWorkersReadinessResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	if s.Draining != nil && s.Draining() {
		return nil, apierror.New(http.StatusServiceUnavailable, "workers are not ready")
	}
	if err := s.Ready(ctx); err != nil {
		httpkit.NoteCause(ctx, err)
		return nil, apierror.New(http.StatusServiceUnavailable, "workers are not ready")
	}
	return workergen.CheckWorkersReadiness200TextResponse("OK"), nil
}

// GetWorkerActions answers the canonical action names, sorted, to a platform
// administrator. The aliases are accepted on save but never listed.
func (s WorkersAPI) GetWorkerActions(
	ctx context.Context,
	_ workergen.GetWorkerActionsRequestObject,
) (workergen.GetWorkerActionsResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	scope, err := authorize(ctx, nil)
	if err != nil {
		return nil, err
	}
	if scope != platform {
		return nil, kernel.ErrForbidden
	}
	return workergen.GetWorkerActions200JSONResponse(catalogue.Names()), nil
}

// GetWorkerActionsMetadata describes every action to a platform
// administrator, and to the administrator of the project projectKey names
// the actions a project worker may use.
func (s WorkersAPI) GetWorkerActionsMetadata(
	ctx context.Context,
	req workergen.GetWorkerActionsMetadataRequestObject,
) (workergen.GetWorkerActionsMetadataResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	scope, err := authorize(ctx, req.Params.ProjectKey)
	if err != nil {
		return nil, err
	}
	all := catalogue.All()
	out := make(workergen.GetWorkerActionsMetadata200JSONResponse, 0, len(all))
	for _, a := range all {
		if scope == platform || a.SupportProjects {
			out = append(out, metadata(a))
		}
	}
	return out, nil
}

// GetWorkerScaffoldTsConfig answers the TypeScript settings an author's
// editor checks a worker with: the language level the transpiler compiles
// to, strict checking, and no output, since the server compiles on save
// [I]. It is authorised as v2/actions is.
func (s WorkersAPI) GetWorkerScaffoldTsConfig(
	ctx context.Context,
	req workergen.GetWorkerScaffoldTsConfigRequestObject,
) (workergen.GetWorkerScaffoldTsConfigResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	if _, err := authorize(ctx, req.Params.ProjectKey); err != nil {
		return nil, err
	}
	options := map[string]any{
		"target": model.ScriptTarget, "module": model.ScriptTarget, "lib": []string{model.ScriptTarget},
		"strict": true, "noEmit": true, "skipLibCheck": true,
	}
	return workergen.GetWorkerScaffoldTsConfig200JSONResponse{
		CompilerOptions: &options,
		Include:         &[]string{"**/*.ts"},
		Exclude:         &[]string{"node_modules"},
	}, nil
}

// GetWorkerOptions answers the settings `jf worker deploy` reads before it
// saves a worker, with edition.maxCodeChars from workers.source_limit. It is
// authorised as v2/actions is.
func (s WorkersAPI) GetWorkerOptions(
	ctx context.Context,
	req workergen.GetWorkerOptionsRequestObject,
) (workergen.GetWorkerOptionsResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	if _, err := authorize(ctx, req.Params.ProjectKey); err != nil {
		return nil, err
	}
	var options workergen.WorkerOptions
	options.Edition.MaxCodeChars = s.Limits.SourceLimit
	options.Edition.MaxVersionNumberChars = model.MaxVersionNumber
	options.Edition.MaxVersionCommitShaChars = model.MaxVersionCommitSha
	options.Edition.MaxVersionDescriptionChars = model.MaxVersionDescription
	options.MinArtifactoryVersionForProjectSupport = minVersionForProjects
	options.IsHistoryEnabled = true
	options.ShouldEncodeSourceCodeInBase64 = httpkit.PtrTo(false)
	return workergen.GetWorkerOptions200JSONResponse(options), nil
}

// metadata is a's ActionMetadata. filterType and mandatoryFilter are left out
// for an action that takes no filter, as the captured documents leave them
// out.
func metadata(a catalogue.Action) workergen.ActionMetadata {
	m := workergen.ActionMetadata{
		Description:      httpkit.PtrTo(a.Description),
		SamplePayload:    httpkit.PtrTo(a.SamplePayload),
		SampleCode:       httpkit.PtrTo(a.SampleCode),
		TypesDefinitions: httpkit.PtrTo(a.TypesDefinitions),
		SupportProjects:  httpkit.PtrTo(a.SupportProjects),
		Async:            httpkit.PtrTo(a.Async),
		WikiUrl:          httpkit.PtrTo(a.WikiURL),
	}
	m.Action = &struct {
		Application *string `json:"application,omitempty"`
		Name        *string `json:"name,omitempty"`
	}{Application: httpkit.PtrTo(string(a.Application)), Name: httpkit.PtrTo(a.Name)}
	if a.ExecutionRequestType != "" {
		m.ExecutionRequestType = httpkit.PtrTo(a.ExecutionRequestType)
	}
	if a.FilterType != catalogue.FilterNone {
		m.FilterType = httpkit.PtrTo(workergen.ActionMetadataFilterType(a.FilterType))
		m.MandatoryFilter = httpkit.PtrTo(a.MandatoryFilter)
	}
	return m
}

// scope is how much of the catalogue a caller may read.
type scope int

const (
	platform scope = iota + 1
	project
)

// authorize admits a platform administrator, and the administrator of the
// project projectKey names (decision 0006: ManagesProject with
// ProjectManage); it refuses anonymous with 401 and anyone else, a project
// administrator who names no project or another one included, with 403
// (baseline rule 12).
func authorize(ctx context.Context, projectKey *string) (scope, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return 0, err //nolint:wrapcheck // the typed refusal carries its status
	}
	d, ok := accessapi.DeciderFrom(ctx)
	switch {
	case !ok:
		// Every request the router serves carries a decider; without one
		// only the principal's own flag can grant anything.
		if p.Admin {
			return platform, nil
		}
	case d.ManagesProject("", accessapi.ProjectManage):
		return platform, nil
	case projectKey != nil && *projectKey != "" && d.ManagesProject(*projectKey, accessapi.ProjectManage):
		return project, nil
	}
	return 0, kernel.ErrForbidden
}
