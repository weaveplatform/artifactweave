package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// wireDelete is a remote delete tracker's type on the wire.
const wireDelete = "delete_release_bundle_version"

func (s DistributionAPI) distributor(ctx context.Context) (*distribution.Distributor, kernel.Principal, error) {
	if s.Distributor == nil {
		return nil, kernel.Principal{}, apierror.ErrNotImplemented
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, p, err //nolint:wrapcheck // the typed refusal carries its status
	}
	return s.Distributor, p, nil
}

// distError answers a distribution Refusal with its own text, 404 for an
// unknown version or tracker and 400 otherwise, and anything else as
// apiError does.
func distError(ctx context.Context, err error) error {
	var r *distribution.Refusal
	if errors.As(err, &r) {
		status := http.StatusBadRequest
		if errors.Is(r.Kind, kernel.ErrNotFound) {
			status = http.StatusNotFound
		}
		return apierror.New(status, r.Msg)
	}
	return apiError(ctx, err)
}

// DistributeReleaseBundleV1Version distributes a signed version to the
// edges its rules select: 200 with the selection on a dry run, which sends
// nothing, and 202 with the tracker id otherwise, the only answers
// jfrog-client-go accepts (decision 0023, "Status codes").
func (s DistributionAPI) DistributeReleaseBundleV1Version(
	ctx context.Context, req distributiongen.DistributeReleaseBundleV1VersionRequestObject,
) (distributiongen.DistributeReleaseBundleV1VersionResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	r := distribution.Request{
		Rules: rulesOf(httpkit.Deref(body.DistributionRules)), DryRun: httpkit.Deref(body.DryRun),
		AutoCreate: httpkit.Deref(body.AutoCreateMissingRepositories),
	}
	if body.Priority != nil {
		r.Priority = model.DistributionPriority(*body.Priority)
	}
	res, err := d.Distribute(ctx, p, req.ReleaseBundleName, req.ReleaseBundleVersion, r)
	if err != nil {
		return nil, distError(ctx, err)
	}
	out := distributiongen.DistributionResponse{Sites: httpkit.PtrTo(sitesBody(res.Sites))}
	if r.DryRun {
		return distributiongen.DistributeReleaseBundleV1Version200JSONResponse(out), nil
	}
	out.Id = httpkit.PtrTo(res.Tracker)
	return distributiongen.DistributeReleaseBundleV1Version202JSONResponse(out), nil
}

// DeleteReleaseBundleV1VersionFromDistributionEdges removes a distributed
// version from the edges its rules select, and with on_success delete from
// this instance once every edge has: 200 with the selection on a dry run,
// which changes nothing, and 202 with the delete tracker's id otherwise,
// the only answers jfrog-client-go accepts (decision 0023, "Status
// codes").
func (s DistributionAPI) DeleteReleaseBundleV1VersionFromDistributionEdges(
	ctx context.Context, req distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdgesRequestObject,
) (distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdgesResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	r := distribution.DeleteRequest{Rules: rulesOf(httpkit.Deref(body.DistributionRules)), DryRun: httpkit.Deref(body.DryRun)}
	if body.OnSuccess != nil {
		r.OnSuccess = model.OnSuccess(*body.OnSuccess)
	}
	res, err := d.Delete(ctx, p, req.ReleaseBundleName, req.ReleaseBundleVersion, r)
	if err != nil {
		return nil, distError(ctx, err)
	}
	out := distributiongen.DistributionResponse{Sites: httpkit.PtrTo(sitesBody(res.Sites))}
	if r.DryRun {
		return distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdges200JSONResponse(out), nil
	}
	out.Id = httpkit.PtrTo(res.Tracker)
	return distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdges202JSONResponse(out), nil
}

// AbortReleaseBundleV1Distribution stops the version's active jobs: 202
// with the edges signalled, 204 when nothing was active.
func (s DistributionAPI) AbortReleaseBundleV1Distribution(
	ctx context.Context, req distributiongen.AbortReleaseBundleV1DistributionRequestObject,
) (distributiongen.AbortReleaseBundleV1DistributionResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	sites, err := d.Abort(ctx, p, req.ReleaseBundleName, req.ReleaseBundleVersion)
	if err != nil {
		return nil, distError(ctx, err)
	}
	if len(sites) == 0 {
		return distributiongen.AbortReleaseBundleV1Distribution204Response{}, nil
	}
	return distributiongen.AbortReleaseBundleV1Distribution202JSONResponse(sitesBody(sites)), nil
}

// GetDistributionEdgeNodes lists the edges, with this instance as the
// source when include_source_artifactory is set, capped by limit.
func (s DistributionAPI) GetDistributionEdgeNodes(
	ctx context.Context, req distributiongen.GetDistributionEdgeNodesRequestObject,
) (distributiongen.GetDistributionEdgeNodesResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	if l := req.Params.Limit; l != nil && *l < 0 {
		return nil, httpkit.BadRequestf("limit %d is negative", *l)
	}
	sites, err := d.EdgeNodes(ctx, p, httpkit.Deref(req.Params.IncludeSourceArtifactory), httpkit.Deref(req.Params.Limit))
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.GetDistributionEdgeNodes200JSONResponse{EdgeNodes: httpkit.PtrTo(sitesBody(sites))}, nil
}

// GetDistributionStatusDetails lists every tracker the caller may read,
// newest first, in the older status object.
func (s DistributionAPI) GetDistributionStatusDetails(
	ctx context.Context, _ distributiongen.GetDistributionStatusDetailsRequestObject,
) (distributiongen.GetDistributionStatusDetailsResponseObject, error) {
	views, err := s.trackers(ctx, "", "")
	if err != nil {
		return nil, err
	}
	return distributiongen.GetDistributionStatusDetails200JSONResponse(views), nil
}

// GetDistributionStatusDetailsByReleaseBundleV1Name lists the trackers of
// every version of the name.
func (s DistributionAPI) GetDistributionStatusDetailsByReleaseBundleV1Name(
	ctx context.Context, req distributiongen.GetDistributionStatusDetailsByReleaseBundleV1NameRequestObject,
) (distributiongen.GetDistributionStatusDetailsByReleaseBundleV1NameResponseObject, error) {
	views, err := s.trackers(ctx, req.ReleaseBundleName, "")
	if err != nil {
		return nil, err
	}
	return distributiongen.GetDistributionStatusDetailsByReleaseBundleV1Name200JSONResponse(views), nil
}

// GetDistributionStatusDetailsByReleaseBundleV1Version lists the trackers
// of one version; 404 once the version is gone, which a remote delete's
// --sync waits for (decision 0023, "Distribution").
func (s DistributionAPI) GetDistributionStatusDetailsByReleaseBundleV1Version(
	ctx context.Context, req distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionRequestObject,
) (distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionResponseObject, error) {
	views, err := s.trackers(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion)
	if err != nil {
		return nil, err
	}
	return distributiongen.GetDistributionStatusDetailsByReleaseBundleV1Version200JSONResponse(views), nil
}

// GetDistributionStatusDetailsByReleaseBundleV1TrackerId reads one tracker
// as the union decision 0023 fixes: the older object jfrog-client-go
// parses (sites[]) with DistributionProgress (edge_nodes[]).
func (s DistributionAPI) GetDistributionStatusDetailsByReleaseBundleV1TrackerId(
	ctx context.Context, req distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerIdRequestObject,
) (distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerIdResponseObject, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := d.Tracker(ctx, p, req.ReleaseBundleName, req.ReleaseBundleVersion, req.DistributionTracker)
	if err != nil {
		return nil, distError(ctx, err)
	}
	return distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerId200JSONResponse(trackerBody(v)), nil
}

func (s DistributionAPI) trackers(ctx context.Context, name, version string) ([]distributiongen.DistributionStatus, error) {
	d, p, err := s.distributor(ctx)
	if err != nil {
		return nil, err
	}
	views, err := d.Trackers(ctx, p, name, version)
	if err != nil {
		return nil, distError(ctx, err)
	}
	out := make([]distributiongen.DistributionStatus, 0, len(views))
	for _, v := range views {
		out = append(out, statusBody(v))
	}
	return out, nil
}

func rulesOf(in []distributiongen.DistributionRule) []model.DistributionRule {
	out := make([]model.DistributionRule, 0, len(in))
	for _, r := range in {
		m := model.DistributionRule{
			SiteName: httpkit.Deref(r.SiteName), CityName: httpkit.Deref(r.CityName),
			CountryCodes: httpkit.Deref(r.CountryCodes),
		}
		if r.Priority != nil {
			m.Priority = model.DistributionPriority(*r.Priority)
		}
		out = append(out, m)
	}
	return out
}

func rulesBody(in []model.DistributionRule) *[]distributiongen.DistributionRule {
	if len(in) == 0 {
		return nil
	}
	out := make([]distributiongen.DistributionRule, 0, len(in))
	for _, r := range in {
		w := distributiongen.DistributionRule{}
		if r.SiteName != "" {
			w.SiteName = httpkit.PtrTo(r.SiteName)
		}
		if r.CityName != "" {
			w.CityName = httpkit.PtrTo(r.CityName)
		}
		if len(r.CountryCodes) > 0 {
			w.CountryCodes = httpkit.PtrTo(append([]string{}, r.CountryCodes...))
		}
		if r.Priority != "" {
			w.Priority = httpkit.PtrTo(distributiongen.DistributionPriorityLevel(r.Priority))
		}
		out = append(out, w)
	}
	return &out
}

func sitesBody(sites []distribution.Site) []distributiongen.PlatformServiceInstance {
	out := make([]distributiongen.PlatformServiceInstance, 0, len(sites))
	for _, s := range sites {
		out = append(out, distributiongen.PlatformServiceInstance{
			ServiceId: httpkit.PtrTo(s.ServiceID), Name: httpkit.PtrTo(s.Name), Type: httpkit.PtrTo(s.Type),
		})
	}
	return out
}

func trackerType(k model.TrackerKind) string {
	if k == model.TrackerDelete {
		return wireDelete
	}
	return string(model.TrackerDistribute)
}

// durationOf is the tracker's running time in milliseconds: to its finish,
// or to the read while it runs.
func durationOf(v distribution.TrackerView) int64 {
	end := v.At
	if !v.Tracker.Finished.IsZero() {
		end = v.Tracker.Finished
	}
	return max(end.Sub(v.Tracker.Created), 0).Milliseconds()
}

// statusBody is v in the older status object, which the list reads answer
// and jfrog-client-go parses.
func statusBody(v distribution.TrackerView) distributiongen.DistributionStatus {
	t := v.Tracker
	out := distributiongen.DistributionStatus{
		DistributionId: t.ID, DistributionFriendlyId: httpkit.PtrTo(t.FriendlyID),
		Type:              httpkit.PtrTo(distributiongen.DistributionStatusType(trackerType(t.Kind))),
		Status:            httpkit.PtrTo(distributiongen.DistributionStatusStatus(v.Status)),
		ReleaseBundleName: httpkit.PtrTo(t.BundleName), ReleaseBundleVersion: httpkit.PtrTo(t.BundleVersion),
		DistributedBy: httpkit.PtrTo(t.CreatedBy), StartTime: httpkit.PtrTo(t.Created.UTC()),
		Duration: httpkit.PtrTo(durationOf(v)), DistributionRules: rulesBody(t.Rules),
		Sites: httpkit.PtrTo(siteStatuses(v.Jobs)),
	}
	if v.VersionCreatedBy != "" {
		out.CreatedBy = httpkit.PtrTo(v.VersionCreatedBy)
	}
	if !t.Finished.IsZero() {
		out.FinishTime = httpkit.PtrTo(t.Finished.UTC())
	}
	return out
}

func siteStatuses(jobs []model.DistributionJob) []distributiongen.DistributionSiteStatus {
	out := make([]distributiongen.DistributionSiteStatus, 0, len(jobs))
	for _, j := range jobs {
		status, general := j.Wire()
		s := distributiongen.DistributionSiteStatus{
			Status:           httpkit.PtrTo(distributiongen.DistributionSiteStatusStatus(status)),
			TotalFiles:       httpkit.PtrTo(j.TotalFiles),
			TotalBytes:       httpkit.PtrTo(j.TotalBytes),
			DistributedFiles: httpkit.PtrTo(j.DistributedFiles),
			DistributedBytes: httpkit.PtrTo(j.DistributedBytes),
		}
		s.TargetArtifactory = &struct {
			Name      *string `json:"name,omitempty"`
			ServiceId *string `json:"service_id,omitempty"`
			Type      *string `json:"type,omitempty"`
		}{Name: httpkit.PtrTo(j.SiteName), ServiceId: httpkit.PtrTo(j.PeerInstanceID), Type: httpkit.PtrTo(distribution.SiteEdge)}
		if general != "" {
			s.GeneralError = httpkit.PtrTo(general)
		}
		if len(j.FileErrors) > 0 {
			s.FileErrors = httpkit.PtrTo(append([]string{}, j.FileErrors...))
		}
		if len(j.FilesInProgress) > 0 {
			s.FilesInProgress = httpkit.PtrTo(append([]string{}, j.FilesInProgress...))
		}
		out = append(out, s)
	}
	return out
}

// trackerBody is v as the tracker-id read answers it: statusBody's fields
// with DistributionProgress's.
func trackerBody(v distribution.TrackerView) distributiongen.DistributionTrackerStatus {
	s := statusBody(v)
	out := distributiongen.DistributionTrackerStatus{
		DistributionId: s.DistributionId, DistributionFriendlyId: s.DistributionFriendlyId,
		Type:              httpkit.PtrTo(distributiongen.DistributionTrackerStatusType(*s.Type)),
		Status:            httpkit.PtrTo(distributiongen.DistributionTrackerStatusStatus(*s.Status)),
		ReleaseBundleName: s.ReleaseBundleName, ReleaseBundleVersion: s.ReleaseBundleVersion,
		CreatedBy: s.CreatedBy, DistributedBy: s.DistributedBy, StartTime: s.StartTime, FinishTime: s.FinishTime,
		Duration: s.Duration, DistributionRules: s.DistributionRules, Sites: s.Sites,
		Started:  httpkit.PtrTo(v.Tracker.Created.UTC().Format(time.RFC3339)),
		Priority: httpkit.PtrTo(distributiongen.DistributionPriorityLevel(v.Tracker.Priority.Or(model.PriorityMedium))),
	}
	nodes := make([]distributiongen.DistributionEdgeNodeStatus, 0, len(v.Jobs))
	for _, j := range v.Jobs {
		status, _ := j.Wire()
		nodes = append(nodes, distributiongen.DistributionEdgeNodeStatus{
			ServiceId: httpkit.PtrTo(j.PeerInstanceID), Name: httpkit.PtrTo(j.SiteName),
			Status:   httpkit.PtrTo(string(status)),
			Priority: httpkit.PtrTo(distributiongen.DistributionPriorityLevel(j.Priority.Or(model.PriorityMedium))),
		})
	}
	out.EdgeNodes = &nodes
	return out
}
