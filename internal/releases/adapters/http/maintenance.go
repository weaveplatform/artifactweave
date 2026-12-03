package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// DistributeDynamicReleaseBundleV1 creates a version from the spec under a
// generated name, signs it and distributes it to the edges the rules
// select, in one call: 202 with the tracker id, the edges, and the
// generated name and version. Rules that select no edge and queries that
// select nothing answer 400 and leave no version behind. Without signing
// it answers 501, as a create with sign_immediately does.
func (s DistributionAPI) DistributeDynamicReleaseBundleV1(
	ctx context.Context, req distributiongen.DistributeDynamicReleaseBundleV1RequestObject,
) (distributiongen.DistributeDynamicReleaseBundleV1ResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	r := distribution.DynamicRequest{
		Rules: rulesOf(body.DistributionRules), Passphrase: httpkit.Deref(req.Params.XGPGPASSPHRASE),
	}
	if body.Spec != nil {
		r.ProjectKey = httpkit.Deref(body.Spec.ProjectKey)
		if r.Spec, err = dynamicSpec(httpkit.Deref(body.Spec.Queries)); err != nil {
			return nil, err
		}
	}
	res, err := d.Dynamic(ctx, p, r)
	if errors.Is(err, distribution.ErrNoDynamic) {
		return nil, apierror.ErrNotImplemented
	}
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.DistributeDynamicReleaseBundleV1202JSONResponse{
		Id: httpkit.PtrTo(res.Tracker), Sites: httpkit.PtrTo(sitesBody(res.Sites)), Name: res.Name, Version: res.Version,
	}, nil
}

// dynamicSpec reads the dynamic request's queries, which the spec leaves
// untyped, in the create body's query shape, so a dynamic version's spec is
// read exactly as a created one's.
func dynamicSpec(queries []any) (model.BundleSpec, error) {
	raw, err := json.Marshal(map[string]any{"spec": map[string]any{"queries": queries}})
	if err != nil {
		return model.BundleSpec{}, httpkit.BadRequestf("spec.queries: %v", err)
	}
	var body distributiongen.ReleaseBundleCreation
	if err := json.Unmarshal(raw, &body); err != nil {
		return model.BundleSpec{}, httpkit.BadRequestf("spec.queries: %v", err)
	}
	c, err := contentOf(body)
	return c.Spec, err
}

// maintenance returns the distributor for a maintenance operation, which
// is an administrator's: 401 or 403 before anything is read.
func (s DistributionAPI) maintenance(ctx context.Context) (*distribution.Distributor, kernel.Principal, error) {
	if s.Distributor == nil {
		return nil, kernel.Principal{}, apierror.ErrNotImplemented
	}
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return nil, p, err //nolint:wrapcheck // the typed refusal carries its status
	}
	return s.Distributor, p, nil
}

// DistributeByLastDays redistributes to one edge each version distributed
// in the window of days ending on date: 200 with how many it started and
// each as <storing repository>/<name>/<version>. A date that is not
// YYYY-MM-DD, a window outside 1 to 7 and an unknown edge answer 400.
func (s DistributionAPI) DistributeByLastDays(
	ctx context.Context, req distributiongen.DistributeByLastDaysRequestObject,
) (distributiongen.DistributeByLastDaysResponseObject, error) {
	d, p, err := s.maintenance(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	r := distribution.LastDaysRequest{
		Date: body.Date, Days: body.LastNumberOfDays, EdgeName: body.EdgeName,
		AutoCreate: httpkit.Deref(body.AutoCreateMissingRepositories),
	}
	if body.Priority != nil {
		r.Priority = model.DistributionPriority(*body.Priority)
	}
	triggered, err := d.RedistributeLastDays(ctx, p, r)
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.DistributeByLastDays200JSONResponse{
		TotalTriggered: httpkit.PtrTo(len(triggered)), Triggered: &triggered,
	}, nil
}

// GenerateMaintenanceExecutionToken issues a single-use token for one
// action, valid for 3 minutes: 200 with the token, which is in no other
// answer, log line or record.
func (s DistributionAPI) GenerateMaintenanceExecutionToken(
	ctx context.Context, req distributiongen.GenerateMaintenanceExecutionTokenRequestObject,
) (distributiongen.GenerateMaintenanceExecutionTokenResponseObject, error) {
	d, p, err := s.maintenance(ctx)
	if err != nil {
		return nil, err
	}
	token, err := d.IssueToken(ctx, p, model.MaintenanceAction(req.ActionType))
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.GenerateMaintenanceExecutionToken200JSONResponse{Token: &token}, nil
}

// ExecuteMaintenanceAction runs UNLOCK_STUCK or STOP_ALL with the token in
// the plain-text body: 202 with the action's report. dryRun defaults to
// true, which reports and changes nothing but the token. A missing,
// unknown, used, expired or other-action token answers 400.
func (s DistributionAPI) ExecuteMaintenanceAction(
	ctx context.Context, req distributiongen.ExecuteMaintenanceActionRequestObject,
) (distributiongen.ExecuteMaintenanceActionResponseObject, error) {
	d, p, err := s.maintenance(ctx)
	if err != nil {
		return nil, err
	}
	dryRun := req.Params.DryRun == nil || *req.Params.DryRun
	token := httpkit.Deref(req.Body)
	var out distributiongen.ExecuteMaintenanceAction202JSONResponse
	switch a := model.MaintenanceAction(req.ActionType); a {
	case model.UnlockStuck:
		stuck, err := d.Unlock(ctx, p, token, dryRun)
		if err != nil {
			return nil, distError(ctx, err)
		}
		err = out.FromUnlockStuckReport(distributiongen.UnlockStuckReport{
			Unlocked: httpkit.PtrTo(!dryRun), StuckDistributions: httpkit.PtrTo(stuckBody(stuck)),
		})
		if err != nil {
			return nil, apiError(ctx, err)
		}
	case model.StopAll:
		rep, err := d.StopAll(ctx, p, token, dryRun)
		if err != nil {
			return nil, distError(ctx, err)
		}
		body := distributiongen.ForceStopAllReport{TasksQueueFlushed: httpkit.PtrTo(rep.Flushed)}
		body.TrackersDbInfo = &struct {
			AffectedEdgeTrackerArtifacts *int `json:"affectedEdgeTrackerArtifacts,omitempty"` //nolint:tagliatelle // the generated report type's names
			AffectedEdgeTrackers         *int `json:"affectedEdgeTrackers,omitempty"`         //nolint:tagliatelle // the generated report type's names
			AffectedTrackers             *int `json:"affectedTrackers,omitempty"`             //nolint:tagliatelle // the generated report type's names
		}{
			AffectedEdgeTrackerArtifacts: httpkit.PtrTo(rep.Artifacts),
			AffectedEdgeTrackers:         httpkit.PtrTo(rep.Jobs),
			AffectedTrackers:             httpkit.PtrTo(rep.Trackers),
		}
		if err := out.FromForceStopAllReport(body); err != nil {
			return nil, apiError(ctx, err)
		}
	default:
		return nil, httpkit.BadRequestf("Maintenance action %q is not UNLOCK_STUCK or STOP_ALL", a)
	}
	return out, nil
}

// GetStuckDistributions lists the stuck distributions, oldest first.
func (s DistributionAPI) GetStuckDistributions(
	ctx context.Context, _ distributiongen.GetStuckDistributionsRequestObject,
) (distributiongen.GetStuckDistributionsResponseObject, error) {
	d, p, err := s.maintenance(ctx)
	if err != nil {
		return nil, err
	}
	stuck, err := d.StuckDistributions(ctx, p)
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.GetStuckDistributions200JSONResponse(stuckBody(stuck)), nil
}

func stuckBody(stuck []distribution.Stuck) []distributiongen.StuckDistribution {
	out := make([]distributiongen.StuckDistribution, 0, len(stuck))
	for _, s := range stuck {
		t := s.Tracker
		out = append(out, distributiongen.StuckDistribution{
			BundleName: httpkit.PtrTo(t.BundleName), BundleVersion: httpkit.PtrTo(t.BundleVersion),
			DistributionTrackerId: httpkit.PtrTo(t.ID), DistributionFriendlyId: httpkit.PtrTo(t.FriendlyID),
			ReleaseBundlesSchema: httpkit.PtrTo(distributiongen.RBV1),
			Status:               httpkit.PtrTo(distributiongen.StuckDistributionStatus(s.Status)),
		})
	}
	return out
}
