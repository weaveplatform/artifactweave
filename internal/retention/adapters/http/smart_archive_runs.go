package retentionhttp

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// SmartArchiveRunsAPI serves Smart V2 archive execution controls and reports.
type SmartArchiveRunsAPI struct {
	Runs     *archive.Runs
	Policies *archive.Policies
}

// KeepsSmartArchiveRunQuery retains malformed dryRun input before the generated
// binder can drop it and accidentally turn a requested dry run into a real run.
func KeepsSmartArchiveRunQuery(r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	keyAndAction, ok := strings.CutPrefix(r.URL.Path, "/artifactory/api/archive/v2/packages/policies/")
	if !ok {
		return false
	}
	key, action, ok := strings.Cut(keyAndAction, "/")
	return ok && key != "" && action == "run"
}

func smartArchiveDryRun(ctx context.Context, req artgen.RunSmartArchivingPolicyRequestObject) (bool, error) {
	query, err := url.ParseQuery(httpkit.RawSearchQuery(ctx))
	if err != nil || len(query["dryRun"]) > 1 {
		return false, httpkit.BadRequestf("invalid smart archive run query")
	}
	return httpkit.Deref(req.Params.DryRun), nil
}

func smartArchiveAccepted(id int64) artgen.RunSmartArchivingPolicy200JSONResponse {
	return artgen.RunSmartArchivingPolicy200JSONResponse{TriggerId: new(int(id))}
}

// RunSmartArchivingPolicy submits a scoped real or dry run through the durable worker.
func (s SmartArchiveRunsAPI) RunSmartArchivingPolicy(
	ctx context.Context, req artgen.RunSmartArchivingPolicyRequestObject,
) (artgen.RunSmartArchivingPolicyResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	dry, err := smartArchiveDryRun(ctx, req)
	if err != nil {
		return nil, err
	}
	run, err := s.Runs.ManualRun(ctx, model.ArchiveSmartV2, req.PolicyKey, dry)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	idempotency.Report(ctx, run.ID)
	return smartArchiveAccepted(run.ID), nil
}

// StopRunningSmartArchivingPolicy requests a cooperative stop for one run.
func (s SmartArchiveRunsAPI) StopRunningSmartArchivingPolicy(
	ctx context.Context, req artgen.StopRunningSmartArchivingPolicyRequestObject,
) (artgen.StopRunningSmartArchivingPolicyResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Body == nil || req.Body.Action != artgen.ArchiveRunStopRequestActionStop || req.RunId <= 0 {
		return nil, httpkit.BadRequestf("a positive runId and the stop action are required")
	}
	if err := s.Runs.Stop(ctx, model.ArchiveSmartV2, int64(req.RunId)); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.StopRunningSmartArchivingPolicy202Response{}, nil
}

// StopAllRunningSmartArchivingPolicies affects only global smart archive runs.
func (s SmartArchiveRunsAPI) StopAllRunningSmartArchivingPolicies(
	ctx context.Context, _ artgen.StopAllRunningSmartArchivingPoliciesRequestObject,
) (artgen.StopAllRunningSmartArchivingPoliciesResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := s.Runs.StopGlobal(ctx); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.StopAllRunningSmartArchivingPolicies202Response{}, nil
}

// DisableAllSmartArchivingPolicies prevents new admissions of global policies.
func (s SmartArchiveRunsAPI) DisableAllSmartArchivingPolicies(
	ctx context.Context, _ artgen.DisableAllSmartArchivingPoliciesRequestObject,
) (artgen.DisableAllSmartArchivingPoliciesResponseObject, error) {
	if s.Policies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := s.Policies.DisableGlobal(ctx); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.DisableAllSmartArchivingPolicies200Response{}, nil
}
