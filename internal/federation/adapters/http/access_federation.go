package federationhttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// AccessTargets is the Access Federation target service
// (accessfed.Targets).
type AccessTargets interface {
	Admit(ctx context.Context) error
	List(ctx context.Context) ([]model.AccessFederationTarget, error)
	Get(ctx context.Context, name string) (model.AccessFederationTarget, error)
	Register(ctx context.Context, t model.AccessFederationTarget) (model.AccessFederationTarget, error)
	Patch(ctx context.Context, name string, p accessfed.Patch) (model.AccessFederationTarget, error)
	Delete(ctx context.Context, name string) error
	Validate(ctx context.Context, peer string) error
	Broadcast(ctx context.Context, name string) (accessfed.BroadcastOutcome, error)
	Peer(ctx context.Context, url string) (model.Peer, error)
	URLs(ctx context.Context) (map[string]string, error)
}

// AccessFederationAPI serves the seven Access Federation operations under
// /access/api/v1/system/federation (decision 0025), a partial of the
// access spec's strict server. Every operation is administrator-only: the
// caller is refused before its body is read. Without Targets, as in a
// router with no store, each keeps the generated 501.
type AccessFederationAPI struct {
	Targets AccessTargets
}

// The entity types a registration selects when it names none: 7.x's four.
// projects and environments are artifactweave's (DV-211) and only sent
// when asked for.
var defaultAccessEntities = []model.FederatedEntity{
	model.EntityUsers, model.EntityGroups, model.EntityPermissions, model.EntityTokens,
}

// GetAllAccessFederations lists every target, ordered by name.
func (a AccessFederationAPI) GetAllAccessFederations(
	ctx context.Context,
	_ accessgen.GetAllAccessFederationsRequestObject,
) (accessgen.GetAllAccessFederationsResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	all, err := a.Targets.List(ctx)
	if err != nil {
		return nil, accessTargetError(ctx, "", err)
	}
	urls, err := a.Targets.URLs(ctx)
	if err != nil {
		return nil, accessTargetError(ctx, "", err)
	}
	out := make([]accessgen.FederationTarget, 0, len(all))
	for _, t := range all {
		out = append(out, accessTargetWire(t, urls))
	}
	return accessgen.GetAllAccessFederations200JSONResponse{Targets: &out}, nil
}

// RegisterAccessFederation registers a peer paired for access-federation,
// named by its Access URL, as a target; force_override is stored and never
// answered.
func (a AccessFederationAPI) RegisterAccessFederation(
	ctx context.Context,
	req accessgen.RegisterAccessFederationRequestObject,
) (accessgen.RegisterAccessFederationResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.Targets.Admit(ctx); err != nil {
		return nil, accessTargetError(ctx, "", err)
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	body := *req.Body
	switch {
	case strings.TrimSpace(body.Name) == "":
		return nil, apierror.New(http.StatusBadRequest, "name is required")
	case strings.TrimSpace(body.Url) == "":
		return nil, apierror.New(http.StatusBadRequest, "url is required")
	}
	t := model.AccessFederationTarget{
		Name: body.Name, Active: body.Active == nil || *body.Active,
		Entities:          slices.Clone(defaultAccessEntities),
		ForceOverride:     body.ForceOverride != nil && *body.ForceOverride,
		GroupFilters:      accessFilterIn(body.GroupFilters),
		PermissionFilters: accessFilterIn(body.PermissionFilters),
	}
	if body.Entities != nil {
		var err error
		if t.Entities, err = accessEntitiesIn(*body.Entities); err != nil {
			return nil, err
		}
	}
	peer, err := a.Targets.Peer(ctx, body.Url)
	if err != nil {
		return nil, accessPeerError(ctx, body.Url, err)
	}
	t.PeerInstanceID = peer.InstanceID
	stored, err := a.Targets.Register(ctx, t)
	if err != nil {
		return nil, accessTargetError(ctx, body.Name, err)
	}
	urls := map[string]string{peer.InstanceID: accessfed.AccessURL(peer.BaseURL)}
	return accessgen.RegisterAccessFederation201JSONResponse(accessTargetWire(stored, urls)), nil
}

// ValidateFederationTarget checks a candidate peer without registering it:
// paired here, answering a signed status read, and paired there.
func (a AccessFederationAPI) ValidateFederationTarget(
	ctx context.Context,
	req accessgen.ValidateFederationTargetRequestObject,
) (accessgen.ValidateFederationTargetResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.Targets.Admit(ctx); err != nil {
		return nil, accessTargetError(ctx, "", err)
	}
	if req.Body == nil || strings.TrimSpace(req.Body.Url) == "" {
		return nil, apierror.New(http.StatusBadRequest, "url is required")
	}
	url := req.Body.Url
	peer, err := a.Targets.Peer(ctx, url)
	if err == nil {
		err = a.Targets.Validate(ctx, peer.InstanceID)
	}
	switch {
	case err == nil:
		return accessgen.ValidateFederationTarget204Response{}, nil
	case errors.Is(err, federated.ErrUnavailable):
		return nil, apierror.New(http.StatusBadRequest, "The peer at "+url+" did not answer a signed status read")
	case peer.InstanceID != "" && errors.Is(err, accessfed.ErrUnpaired):
		return nil, apierror.New(http.StatusBadRequest,
			"The peer at "+url+" does not hold an access-federation pairing with this instance")
	default:
		return nil, accessPeerError(ctx, url, err)
	}
}

// GetAccessFederation answers one target.
func (a AccessFederationAPI) GetAccessFederation(
	ctx context.Context,
	req accessgen.GetAccessFederationRequestObject,
) (accessgen.GetAccessFederationResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.admitName(ctx, req.ServerName); err != nil {
		return nil, err
	}
	t, err := a.Targets.Get(ctx, req.ServerName)
	if err != nil {
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	urls, err := a.Targets.URLs(ctx)
	if err != nil {
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	return accessgen.GetAccessFederation200JSONResponse(accessTargetWire(t, urls)), nil
}

// UpdateAccessFederation changes a target's entity types, filters or
// active flag; a name or url other than the stored one is refused.
func (a AccessFederationAPI) UpdateAccessFederation(
	ctx context.Context,
	req accessgen.UpdateAccessFederationRequestObject,
) (accessgen.UpdateAccessFederationResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.admitName(ctx, req.ServerName); err != nil {
		return nil, err
	}
	body := req.JSONBody
	if body == nil {
		body = req.ApplicationMergePatchPlusJSONBody
	}
	if body == nil {
		return nil, errNoBody
	}
	p := accessfed.Patch{Active: body.Active, Name: body.Name, URL: body.Url}
	if body.Entities != nil {
		es, err := accessEntitiesIn(*body.Entities)
		if err != nil {
			return nil, err
		}
		p.Entities = &es
	}
	if body.GroupFilters != nil {
		f := accessFilterIn(body.GroupFilters)
		p.GroupFilters = &f
	}
	if body.PermissionFilters != nil {
		f := accessFilterIn(body.PermissionFilters)
		p.PermissionFilters = &f
	}
	t, err := a.Targets.Patch(ctx, req.ServerName, p)
	if err != nil {
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	urls, err := a.Targets.URLs(ctx)
	if err != nil {
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	return accessgen.UpdateAccessFederation200JSONResponse(accessTargetWire(t, urls)), nil
}

// DeleteAccessFederation removes a target; what it received stays on it.
func (a AccessFederationAPI) DeleteAccessFederation(
	ctx context.Context,
	req accessgen.DeleteAccessFederationRequestObject,
) (accessgen.DeleteAccessFederationResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.admitName(ctx, req.ServerName); err != nil {
		return nil, err
	}
	if err := a.Targets.Delete(ctx, req.ServerName); err != nil {
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	return accessgen.DeleteAccessFederation204Response{}, nil
}

// FullBroadcastAccessFederation runs a full broadcast to a target: 202
// queued, 204 sent, 304 nothing to send.
func (a AccessFederationAPI) FullBroadcastAccessFederation(
	ctx context.Context,
	req accessgen.FullBroadcastAccessFederationRequestObject,
) (accessgen.FullBroadcastAccessFederationResponseObject, error) {
	if a.Targets == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.admitName(ctx, req.ServerName); err != nil {
		return nil, err
	}
	out, err := a.Targets.Broadcast(ctx, req.ServerName)
	var refusal *federated.RemoteRefusal
	switch {
	case errors.As(err, &refusal):
		return nil, apierror.New(http.StatusBadRequest,
			fmt.Sprintf("Federation target %s refused the full broadcast (%d): %s", req.ServerName, refusal.Status, refusal.Message))
	case err != nil:
		return nil, accessTargetError(ctx, req.ServerName, err)
	}
	switch out {
	case accessfed.BroadcastQueued:
		return accessgen.FullBroadcastAccessFederation202Response{}, nil
	case accessfed.BroadcastSent:
		return accessgen.FullBroadcastAccessFederation204Response{}, nil
	default:
		return accessgen.FullBroadcastAccessFederation304Response{}, nil
	}
}

// admitName refuses a caller who is not an administrator, then a blank
// server name, in 7.x's order: the name is the operation's to check.
func (a AccessFederationAPI) admitName(ctx context.Context, name string) error {
	if err := a.Targets.Admit(ctx); err != nil {
		return accessTargetError(ctx, name, err)
	}
	if strings.TrimSpace(name) == "" {
		return apierror.New(http.StatusBadRequest, "Server name is blank")
	}
	return nil
}

// accessEntitiesIn reads the wire's lowercase entity names; an unknown or
// repeated one answers 400.
func accessEntitiesIn[E ~string](in []E) ([]model.FederatedEntity, error) {
	out := make([]model.FederatedEntity, 0, len(in))
	for _, e := range in {
		m := model.FederatedEntity(strings.ToUpper(string(e)))
		if string(e) != strings.ToLower(string(e)) || !slices.Contains(model.FederatedEntities(), m) {
			return nil, apierror.New(http.StatusBadRequest, fmt.Sprintf(
				"entities: %q is not one of users, groups, permissions, tokens, projects, environments", string(e)))
		}
		if slices.Contains(out, m) {
			return nil, apierror.New(http.StatusBadRequest, fmt.Sprintf("entities: %q is listed more than once", string(e)))
		}
		out = append(out, m)
	}
	return out, nil
}

func accessFilterIn(f *accessgen.PatternFilter) model.PatternFilter {
	if f == nil {
		return model.PatternFilter{}
	}
	var out model.PatternFilter
	if f.IncludePatterns != nil {
		out.Include = slices.Clone(*f.IncludePatterns)
	}
	if f.ExcludePatterns != nil {
		out.Exclude = slices.Clone(*f.ExcludePatterns)
	}
	return out
}

func accessFilterWire(f model.PatternFilter) *accessgen.PatternFilter {
	include, exclude := slices.Clone(f.Include), slices.Clone(f.Exclude)
	if include == nil {
		include = []string{}
	}
	if exclude == nil {
		exclude = []string{}
	}
	return &accessgen.PatternFilter{IncludePatterns: &include, ExcludePatterns: &exclude}
}

// accessTargetWire writes a target as every read answers it. Each field is
// present, empty filters included, so a client compares whole objects;
// force_override is write-only and never written. The url is the peer's
// Access URL, absent once the peer is no longer paired.
func accessTargetWire(t model.AccessFederationTarget, urls map[string]string) accessgen.FederationTarget {
	entities := make([]accessgen.FederationTargetEntities, 0, len(t.Entities))
	for _, e := range t.Entities {
		entities = append(entities, accessgen.FederationTargetEntities(strings.ToLower(string(e))))
	}
	out := accessgen.FederationTarget{
		Name: &t.Name, Active: &t.Active, Entities: &entities,
		GroupFilters: accessFilterWire(t.GroupFilters), PermissionFilters: accessFilterWire(t.PermissionFilters),
	}
	if url, ok := urls[t.PeerInstanceID]; ok {
		out.Url = &url
	}
	return out
}

// accessPeerError answers a URL that names no peer paired for
// access-federation with 400.
func accessPeerError(ctx context.Context, url string, err error) error {
	if errors.Is(err, accessfed.ErrUnpaired) {
		return apierror.New(http.StatusBadRequest,
			"No peer paired with this instance for access-federation has the URL "+url)
	}
	return accessTargetError(ctx, "", err)
}

// accessTargetError renders a target operation's error in the access
// envelope: authority refusals keep their status, an unknown target is
// 404, a taken name or peer 409, a fixed field 400, and anything else a
// 500 whose cause goes to the log.
func accessTargetError(ctx context.Context, name string, err error) error {
	var typed *apierror.Error
	switch {
	case errors.As(err, &typed) && typed.Status < http.StatusInternalServerError:
		return err
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "Federation target "+name+" not found")
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusConflict,
			"A federation target named "+name+", or for the same peer, already exists")
	case errors.Is(err, accessfed.ErrNameFixed):
		return apierror.New(http.StatusBadRequest, "The name of federation target "+name+" cannot be changed")
	case errors.Is(err, accessfed.ErrURLFixed):
		return apierror.New(http.StatusBadRequest, "The url of federation target "+name+" cannot be changed")
	case errors.Is(err, accessfed.ErrUnpaired):
		// A broadcast to a target whose peer was unpaired since, or a
		// registration whose peer was unpaired after its URL was resolved.
		return apierror.New(http.StatusBadRequest,
			"The peer of federation target "+name+" is not paired for access-federation")
	case errors.Is(err, kernel.ErrInvalid):
		return apierror.New(http.StatusBadRequest, "Invalid federation target "+name)
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
