package federationhttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	pfedgen "github.com/weaveplatform/artifactweave/internal/platform/gen/pfed"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// FollowerReader reads follower JPDs through the JPD view
// (topology.Service), so pfed and Grid report one follower alike.
type FollowerReader interface {
	Followers(ctx context.Context) ([]api.JPD, error)
	Follower(ctx context.Context, id string) (api.JPD, error)
}

// FollowerPairing adds, moves and removes followers (pairing.Service).
type FollowerPairing interface {
	AddFollower(ctx context.Context, id, base, token, self string) error
	UpdateFollower(ctx context.Context, id, base, token, self string) error
	RemoveFollower(ctx context.Context, id string) error
}

// PfedAPI serves pfed (decision 0025, "Platform federations"): the
// follower JPDs and the federations that group them. Every operation is
// administrator-only: the reader, the pairing service and the federations
// each refuse any other caller first. Without its service an operation
// keeps the generated 501.
type PfedAPI struct {
	Followers FollowerReader
	Pairing   FollowerPairing
	// Federations stores federations as configuration; P27 moves the
	// Curation data they name.
	Federations FederationManager
	// FederatedBase returns federatedRepoUrlBase, "" when it is not set:
	// the base URL this instance pairs as, as for the service_trust
	// redeem (ServiceTrustAPI.FederatedBase), so a follower records this
	// instance under the URL it is reached at either way. Nil uses the
	// request's base URL.
	FederatedBase func(ctx context.Context) (string, error)
}

// self is the base URL this instance pairs as.
func (a PfedAPI) self(ctx context.Context) (string, error) {
	if a.FederatedBase != nil {
		base, err := a.FederatedBase(ctx)
		if err != nil || base != "" {
			return base, err
		}
	}
	return baseurl.From(ctx), nil
}

func (a PfedAPI) served() bool { return a.Followers != nil && a.Pairing != nil }

// ListFollowerJpds lists the followers, ordered by id.
func (a PfedAPI) ListFollowerJpds(
	ctx context.Context,
	_ pfedgen.ListFollowerJpdsRequestObject,
) (pfedgen.ListFollowerJpdsResponseObject, error) {
	if !a.served() {
		return nil, apierror.ErrNotImplemented
	}
	jpds, err := a.Followers.Followers(ctx)
	if err != nil {
		return nil, pfedError(ctx, "", err)
	}
	out := make(pfedgen.ListFollowerJpds200JSONResponse, 0, len(jpds))
	for _, j := range jpds {
		out = append(out, followerWire(j))
	}
	return out, nil
}

// AddFollowerJpd pairs with a follower for platform-federation and adds it
// under the given id; the answer is the follower as the JPD view now
// reads it.
func (a PfedAPI) AddFollowerJpd(
	ctx context.Context,
	req pfedgen.AddFollowerJpdRequestObject,
) (pfedgen.AddFollowerJpdResponseObject, error) {
	if !a.served() {
		return nil, apierror.ErrNotImplemented
	}
	var body pfedgen.CreateJpdRequest
	if req.Body != nil {
		body = *req.Body
	}
	self, err := a.self(ctx)
	if err == nil {
		err = a.Pairing.AddFollower(ctx, body.Id, body.Url, deref(body.PairingToken), self)
	}
	if err != nil {
		return nil, pfedError(ctx, body.Id, err)
	}
	j, err := a.Followers.Follower(ctx, body.Id)
	if err != nil {
		return nil, pfedError(ctx, body.Id, err)
	}
	return pfedgen.AddFollowerJpd201JSONResponse(followerWire(j)), nil
}

// GetFollowerJpd answers one follower's URL.
func (a PfedAPI) GetFollowerJpd(
	ctx context.Context,
	req pfedgen.GetFollowerJpdRequestObject,
) (pfedgen.GetFollowerJpdResponseObject, error) {
	if !a.served() {
		return nil, apierror.ErrNotImplemented
	}
	j, err := a.Followers.Follower(ctx, req.Id)
	if err != nil {
		return nil, pfedError(ctx, req.Id, err)
	}
	return pfedgen.GetFollowerJpd200JSONResponse{Url: &j.URL}, nil
}

// UpdateFollowerJpd moves a follower to a new URL and renews its trust
// with a fresh pairing token.
func (a PfedAPI) UpdateFollowerJpd(
	ctx context.Context,
	req pfedgen.UpdateFollowerJpdRequestObject,
) (pfedgen.UpdateFollowerJpdResponseObject, error) {
	if !a.served() {
		return nil, apierror.ErrNotImplemented
	}
	var body pfedgen.UpdateJpdRequest
	if req.Body != nil {
		body = *req.Body
	}
	self, err := a.self(ctx)
	if err == nil {
		err = a.Pairing.UpdateFollower(ctx, req.Id, body.Url, deref(body.PairingToken), self)
	}
	if err != nil {
		return nil, pfedError(ctx, req.Id, err)
	}
	return pfedgen.UpdateFollowerJpd204Response{}, nil
}

// DeleteFollowerJpd ends a follower's platform-federation trust only.
func (a PfedAPI) DeleteFollowerJpd(
	ctx context.Context,
	req pfedgen.DeleteFollowerJpdRequestObject,
) (pfedgen.DeleteFollowerJpdResponseObject, error) {
	if !a.served() {
		return nil, apierror.ErrNotImplemented
	}
	if err := a.Pairing.RemoveFollower(ctx, req.Id); err != nil {
		return nil, pfedError(ctx, req.Id, err)
	}
	return pfedgen.DeleteFollowerJpd204Response{}, nil
}

// followerWire writes a follower as pfed lists it: its id and URL.
func followerWire(j api.JPD) pfedgen.JpdResponse {
	return pfedgen.JpdResponse{Id: &j.FollowerID, Url: &j.URL}
}

// pfedError renders a follower operation's error in pfed's envelope, the
// status as an integer code. A pairing refusal (a bad id, URL or token, or
// a follower that cannot be reached or refuses) is the spec's 400 with the
// refusal's reason; authority refusals keep their status; anything else is
// a 500 whose cause goes to the log.
func pfedError(ctx context.Context, id string, err error) error {
	var (
		refusal *pairing.Refusal
		typed   *apierror.Error
	)
	switch {
	case errors.As(err, &refusal):
		return apierror.New(http.StatusBadRequest, refusal.Reason)
	case errors.As(err, &typed) && typed.Status < http.StatusInternalServerError:
		return err
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "No follower JPD has id "+id)
	case errors.Is(err, pairing.ErrAlreadyFollower):
		return apierror.New(http.StatusConflict, "The instance is already a follower JPD under another id")
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusConflict, "A follower JPD with id "+id+" already exists")
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
