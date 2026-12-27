package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	peerclient "github.com/weaveplatform/artifactweave/pkg/client/peer"
)

// ConfigRemote is configSync's transport (federated.Remote): the signed
// peer client calling a member's PUT /repositories/{repoKey}.
type ConfigRemote struct{ Factory *Factory }

var _ federated.Remote = ConfigRemote{}

// PutConfiguration sends cfg for the member's repository remoteKey under
// stamp, in the two headers the signature covers (corepeer.HeaderConfigCounter);
// an unstamped configuration sends neither, as a member that predates stamps
// does. forced sends corepeer.HeaderConfigForce, and the stamp of a member
// that declined it is returned. Its answer is verified with the key recorded
// for peer. No verified answer,
// whether the network failed or an answer did not verify, is
// federated.ErrUnavailable; a verified status other than 204 is the
// member's refusal.
func (r ConfigRemote) PutConfiguration(
	ctx context.Context,
	peer model.Peer,
	remoteKey, stream string,
	cfg map[string]any,
	stamp model.ConfigStamp,
	forced bool,
) (model.ConfigStamp, error) {
	var none model.ConfigStamp
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return none, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	defer c.Close()
	api, err := c.API()
	if err != nil {
		return none, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	params := &peerclient.PutRepositoryConfigurationParams{}
	if stamp.Stamped() {
		params.ArtifactweaveConfigCounter, params.ArtifactweaveConfigOrigin = &stamp.Counter, &stamp.Origin
	}
	if forced {
		params.ArtifactweaveConfigForce = &forced
	}
	resp, err := api.PutRepositoryConfigurationWithResponse(ctx, remoteKey, params,
		peerclient.RepositoryConfiguration{Stream: stream, Configuration: cfg})
	if err != nil {
		if errors.Is(err, outbound.ErrConfiguration) || errors.Is(err, ErrTooLarge) {
			return none, fmt.Errorf("peer call: %w", err)
		}
		return none, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	if resp.StatusCode() == http.StatusNoContent {
		return heldStamp(resp.HTTPResponse.Header), nil
	}
	refusal := &federated.RemoteRefusal{Status: resp.StatusCode()}
	for _, e := range []*peerclient.ErrorResponse{resp.JSON400, resp.JSON403, resp.JSON409} {
		if e != nil {
			refusal.Message = e.Message
		}
	}
	return none, refusal
}

// heldStamp reads the stamp a member answers a forced send it declined
// with, from an answer whose signature the client has verified and which
// covers the two fields whenever they are present. Anything that is not a
// stamp reads as none: the sender then treats the send as delivered, which
// is what a member that predates forcing answers.
func heldStamp(h http.Header) model.ConfigStamp {
	counter, err := strconv.ParseInt(h.Get(corepeer.HeaderConfigCounter), 10, 64)
	held := model.ConfigStamp{Counter: counter, Origin: h.Get(corepeer.HeaderConfigOrigin)}
	if err != nil || !held.Stamped() || !held.Valid() {
		return model.ConfigStamp{}
	}
	return held
}

// RequestResync asks the member to resynchronise stream from this
// instance with a full sync, forced or not (POST /streams/{stream}/resync).
// No verified answer is federated.ErrUnavailable, as PutConfiguration's;
// a verified status other than 204 is the member's refusal.
func (r ConfigRemote) RequestResync(ctx context.Context, peer model.Peer, stream string, forced bool) error {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	defer c.Close()
	api, err := c.API()
	if err != nil {
		return fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	resp, err := api.RequestResyncWithResponse(ctx, stream, &peerclient.RequestResyncParams{},
		peerclient.ResyncRequest{Forced: forced})
	if err != nil {
		if errors.Is(err, outbound.ErrConfiguration) || errors.Is(err, ErrTooLarge) {
			return fmt.Errorf("peer call: %w", err)
		}
		return fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	if resp.StatusCode() == http.StatusNoContent {
		return nil
	}
	refusal := &federated.RemoteRefusal{Status: resp.StatusCode()}
	for _, e := range []*peerclient.ErrorResponse{resp.JSON400, resp.JSON403, resp.JSON404} {
		if e != nil {
			refusal.Message = e.Message
		}
	}
	return refusal
}

// Configuration reads a member's shared configuration over the same verified
// peer transport as configSync. Network failures are availability failures,
// never evidence that the repository configurations differ.
func (r ConfigRemote) Configuration(ctx context.Context, peer model.Peer, key string) (map[string]any, error) {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	defer c.Close()
	api, err := c.API()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	resp, err := api.GetRepositoryConfigurationWithResponse(ctx, key, &peerclient.GetRepositoryConfigurationParams{})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil || resp.JSON200.Stream != model.RepositoryStream(key) {
		return nil, &federated.RemoteRefusal{Status: resp.StatusCode(), Message: "member did not provide its repository configuration"}
	}
	return resp.JSON200.Configuration, nil
}
