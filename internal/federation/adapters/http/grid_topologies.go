package federationhttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TopologyManager is the administrator's Grid topology service
// (topology.Service).
type TopologyManager interface {
	ListTopologies(ctx context.Context) (topology.TopologyList, error)
	GetTopology(ctx context.Context, key string) (api.GridTopology, error)
	CreateTopology(ctx context.Context, in topology.TopologyInput) (api.GridTopology, error)
	UpdateTopology(ctx context.Context, key string, p topology.TopologyPatch, force bool) (api.GridTopology, error)
	DeleteTopology(ctx context.Context, key string) error
}

// errNoBody refuses a create or update without a JSON body, which the
// generated decoder passes on as a nil body.
var errNoBody = apierror.New(http.StatusBadRequest, "A JSON request body is required")

// ListGridTopologies lists every topology, administrators only.
func (g GridAPI) ListGridTopologies(
	ctx context.Context,
	_ gridgen.ListGridTopologiesRequestObject,
) (gridgen.ListGridTopologiesResponseObject, error) {
	if g.Topologies == nil {
		return nil, apierror.ErrNotImplemented
	}
	list, err := g.Topologies.ListTopologies(ctx)
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	out := gridgen.ListGridTopologies200JSONResponse{
		Topologies: make([]gridgen.TopologyResponse, 0, len(list.Topologies)),
		Total:      len(list.Topologies),
		//nolint:gosec // a count of paired peers, nowhere near 2^31
		EligibleJpdCount: int32(list.Eligible),
	}
	for _, t := range list.Topologies {
		out.Topologies = append(out.Topologies, topologyWire(t))
	}
	return out, nil
}

// GetGridTopology reads one topology, administrators only.
func (g GridAPI) GetGridTopology(
	ctx context.Context,
	req gridgen.GetGridTopologyRequestObject,
) (gridgen.GetGridTopologyResponseObject, error) {
	if g.Topologies == nil {
		return nil, apierror.ErrNotImplemented
	}
	t, err := g.Topologies.GetTopology(ctx, req.Key)
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	return gridgen.GetGridTopology200JSONResponse(topologyWire(t)), nil
}

// CreateGridTopology stores a topology, administrators only; a request
// that fails validation answers 400 with a detail per failing site.
func (g GridAPI) CreateGridTopology(
	ctx context.Context,
	req gridgen.CreateGridTopologyRequestObject,
) (gridgen.CreateGridTopologyResponseObject, error) {
	if g.Topologies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	in := topology.TopologyInput{Name: req.Body.Name, Sites: siteNames(req.Body.Sites)}
	if req.Body.Description != nil {
		in.Description = *req.Body.Description
	}
	t, err := g.Topologies.CreateTopology(ctx, in)
	if v, ok := validationError(err); ok {
		return gridgen.CreateGridTopology400JSONResponse(v), nil
	}
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	return gridgen.CreateGridTopology201JSONResponse(topologyWire(t)), nil
}

// UpdateGridTopology changes a topology, administrators only.
func (g GridAPI) UpdateGridTopology(
	ctx context.Context,
	req gridgen.UpdateGridTopologyRequestObject,
) (gridgen.UpdateGridTopologyResponseObject, error) {
	if g.Topologies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	p := topology.TopologyPatch{Name: req.Body.Name, Description: req.Body.Description}
	if req.Body.Sites != nil {
		names := siteNames(*req.Body.Sites)
		p.Sites = &names
	}
	force := req.Params.Force != nil && *req.Params.Force
	t, err := g.Topologies.UpdateTopology(ctx, req.Key, p, force)
	if v, ok := validationError(err); ok {
		return gridgen.UpdateGridTopology400JSONResponse(v), nil
	}
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	return gridgen.UpdateGridTopology200JSONResponse(topologyWire(t)), nil
}

// DeleteGridTopology removes a topology, administrators only. force is
// accepted and changes nothing: the delete has no per-site federation to
// clean up that could fail.
func (g GridAPI) DeleteGridTopology(
	ctx context.Context,
	req gridgen.DeleteGridTopologyRequestObject,
) (gridgen.DeleteGridTopologyResponseObject, error) {
	if g.Topologies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := g.Topologies.DeleteTopology(ctx, req.Key); err != nil {
		return nil, topologyError(ctx, err)
	}
	return gridgen.DeleteGridTopology204Response{}, nil
}

func siteNames(in []gridgen.SiteRequest) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, s.SiteName)
	}
	return out
}

// topologyWire writes every field, empty ones included, as jpdWire does.
func topologyWire(t api.GridTopology) gridgen.TopologyResponse {
	created, modified := t.Created.UTC(), t.Modified.UTC()
	out := gridgen.TopologyResponse{
		Key: t.Key, Name: t.Name, Description: &t.Description,
		Created: &created, Modified: &modified,
		Sites: make([]gridgen.TopologySiteResponse, 0, len(t.Sites)),
	}
	for _, s := range t.Sites {
		status := gridgen.TopologySiteResponseStatus(s.Status)
		out.Sites = append(out.Sites, gridgen.TopologySiteResponse{
			SiteName: &s.Name, JpdId: &s.JPDID, IsCurrent: &s.Local,
			Location: &gridgen.JPDLocation{CityName: &s.Location.CityName, CountryCode: &s.Location.CountryCode},
			Status:   &status, StatusDescription: &s.StatusDescription,
		})
	}
	return out
}

// validationError is a refused site list or name as the 400 body the spec
// gives create and update: Grid's envelope with a detail per failing site.
func validationError(err error) (gridgen.TopologyValidationError, bool) {
	var refusal *topology.Error
	if !errors.As(err, &refusal) || !errors.Is(refusal.Kind, kernel.ErrInvalid) {
		return gridgen.TopologyValidationError{}, false
	}
	out := gridgen.TopologyValidationError{Code: "BAD_REQUEST", Message: refusal.Message}
	if len(refusal.Details) > 0 {
		details := make([]gridgen.ValidationDetail, 0, len(refusal.Details))
		for _, d := range refusal.Details {
			details = append(details, gridgen.ValidationDetail{
				SourceSite: &d.SourceSite, SourceSiteName: &d.SourceSiteName,
				TargetSite: &d.TargetSite, TargetSiteName: &d.TargetSiteName,
				Status: &d.Status, Description: &d.Description,
			})
		}
		out.Details = &details
	}
	return out, true
}

// topologyError renders a topology refusal in Grid's envelope with its own
// message, and anything else as gridError does.
func topologyError(ctx context.Context, err error) error {
	var refusal *topology.Error
	if errors.As(err, &refusal) {
		switch {
		case errors.Is(refusal.Kind, kernel.ErrNotFound):
			return apierror.New(http.StatusNotFound, refusal.Message)
		case errors.Is(refusal.Kind, kernel.ErrConflict):
			return apierror.New(http.StatusConflict, refusal.Message)
		case errors.Is(refusal.Kind, kernel.ErrInvalid):
			return apierror.New(http.StatusBadRequest, refusal.Message)
		}
	}
	return gridError(ctx, err)
}
