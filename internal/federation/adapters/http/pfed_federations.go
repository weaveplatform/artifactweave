package federationhttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	pfedgen "github.com/weaveplatform/artifactweave/internal/platform/gen/pfed"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// FederationManager creates, reads and deletes platform federations
// (topology.Federations).
type FederationManager interface {
	Create(ctx context.Context, f topology.NewFederation) (model.PlatformFederation, error)
	List(ctx context.Context) ([]model.PlatformFederation, error)
	Get(ctx context.Context, id string) (model.PlatformFederation, error)
	Delete(ctx context.Context, id string) error
}

// ListFederations lists the federations' ids and names, ordered by name.
func (a PfedAPI) ListFederations(
	ctx context.Context,
	_ pfedgen.ListFederationsRequestObject,
) (pfedgen.ListFederationsResponseObject, error) {
	if a.Federations == nil {
		return nil, apierror.ErrNotImplemented
	}
	all, err := a.Federations.List(ctx)
	if err != nil {
		return nil, federationError(ctx, "", err)
	}
	out := make(pfedgen.ListFederations200JSONResponse, 0, len(all))
	for _, f := range all {
		out = append(out, pfedgen.FederationSummary{Id: &f.ID, Name: &f.Name})
	}
	return out, nil
}

// CreateFederation stores a federation of followers; the answer is the
// stored federation with its generated id.
func (a PfedAPI) CreateFederation(
	ctx context.Context,
	req pfedgen.CreateFederationRequestObject,
) (pfedgen.CreateFederationResponseObject, error) {
	if a.Federations == nil {
		return nil, apierror.ErrNotImplemented
	}
	var body pfedgen.CreateFederationRequest
	if req.Body != nil {
		body = *req.Body
	}
	in := topology.NewFederation{Name: body.Name, Description: deref(body.Description)}
	if body.ConnectionGroups != nil {
		in.Groups = make(map[string][]string, len(body.ConnectionGroups))
		for key, g := range body.ConnectionGroups {
			in.Groups[key] = g.TargetJpdIds
		}
	}
	for _, e := range body.Entities {
		in.Entities = append(in.Entities, string(e.Type))
	}
	f, err := a.Federations.Create(ctx, in)
	if err != nil {
		return nil, federationError(ctx, body.Name, err)
	}
	return pfedgen.CreateFederation201JSONResponse(federationWire(f)), nil
}

// GetFederation answers one federation in full.
func (a PfedAPI) GetFederation(
	ctx context.Context,
	req pfedgen.GetFederationRequestObject,
) (pfedgen.GetFederationResponseObject, error) {
	if a.Federations == nil {
		return nil, apierror.ErrNotImplemented
	}
	f, err := a.Federations.Get(ctx, req.Id)
	if err != nil {
		return nil, federationError(ctx, req.Id, err)
	}
	return pfedgen.GetFederation200JSONResponse(federationWire(f)), nil
}

// DeleteFederation removes a federation; its followers stay added.
func (a PfedAPI) DeleteFederation(
	ctx context.Context,
	req pfedgen.DeleteFederationRequestObject,
) (pfedgen.DeleteFederationResponseObject, error) {
	if a.Federations == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.Federations.Delete(ctx, req.Id); err != nil {
		return nil, federationError(ctx, req.Id, err)
	}
	return pfedgen.DeleteFederation204Response{}, nil
}

// federationWire writes a federation as createFederation and
// getFederation answer it. Every field is present, an empty description
// and an empty follower list included, as the spec's examples show them.
func federationWire(f model.PlatformFederation) pfedgen.FederationDetails {
	groups := make(map[string]pfedgen.ConnectionGroup, len(f.ConnectionGroups))
	for key, ids := range f.ConnectionGroups {
		if ids == nil {
			ids = []string{}
		}
		groups[key] = pfedgen.ConnectionGroup{TargetJpdIds: ids}
	}
	entities := make([]pfedgen.EntityConfig, 0, len(f.Entities))
	for _, e := range f.Entities {
		entities = append(entities, pfedgen.EntityConfig{Type: pfedgen.EntityConfigType(e)})
	}
	return pfedgen.FederationDetails{
		Id: &f.ID, Name: &f.Name, Description: &f.Description,
		ConnectionGroups: &groups, Entities: &entities,
	}
}

// federationError renders a federation operation's error in pfed's
// envelope: a refusal is the spec's 400 with its reason, an unknown id
// 404 and a taken name 409, each naming subject, authority refusals keep their status, and
// anything else is a 500 whose cause goes to the log.
func federationError(ctx context.Context, subject string, err error) error {
	var (
		refusal *topology.FederationRefusal
		typed   *apierror.Error
	)
	switch {
	case errors.As(err, &refusal):
		return apierror.New(http.StatusBadRequest, refusal.Reason)
	case errors.As(err, &typed) && typed.Status < http.StatusInternalServerError:
		return err
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "No federation has id "+subject)
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusConflict, "A federation named "+subject+" already exists")
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
