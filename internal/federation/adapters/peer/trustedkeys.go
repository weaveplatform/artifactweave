package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	peerclient "github.com/weaveplatform/artifactweave/pkg/client/peer"
)

// TrustedKeyService is the receiving side of bundle signing key
// propagation that the peer API's PUT /trusted-keys calls
// (pairing.Service).
type TrustedKeyService interface {
	ReceiveTrustedKeys(ctx context.Context, caller model.Peer, keys []api.PublicKey) error
}

// ShareTrustedKeys adds a distribution peer's public bundle signing keys
// to the keys this instance trusts (decision 0023, "Trusted keys"). The
// messages name an alias at most, never a key.
func (s PairServer) ShareTrustedKeys(
	ctx context.Context,
	req peergen.ShareTrustedKeysRequestObject,
) (peergen.ShareTrustedKeysResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if req.Body == nil {
		return nil, apierror.New(http.StatusBadRequest, "The body is required")
	}
	if s.TrustedKeys == nil {
		return nil, fmt.Errorf("trusted key sharing unavailable: %w", errNoKeyService)
	}
	keys := make([]api.PublicKey, len(req.Body.Keys))
	for i, k := range req.Body.Keys {
		keys[i] = api.PublicKey{Alias: k.Alias, PublicKey: k.PublicKey}
	}
	err := s.TrustedKeys.ReceiveTrustedKeys(ctx, caller, keys)
	var conflict *pairing.TrustedKeyConflictError
	switch {
	case errors.Is(err, pairing.ErrNotDistributionPeer):
		return nil, apierror.New(http.StatusForbidden, "The caller does not hold distribution with this instance")
	case errors.As(err, &conflict):
		return nil, apierror.New(http.StatusConflict, fmt.Sprintf("The alias %q holds another key here", conflict.Alias))
	case errors.Is(err, pairing.ErrInvalidTrustedKeys):
		return nil, apierror.New(http.StatusBadRequest, err.Error())
	case err != nil:
		return nil, err //nolint:wrapcheck // the strict error handler answers 500 and logs the cause
	}
	return peergen.ShareTrustedKeys204Response{}, nil
}

// ShareTrustedKeys sends keys to peer's PUT /trusted-keys; the answer is
// verified with the key recorded for peer. Only the alias and the public
// key of each travel: api.PublicKey has no other field.
func (r PairRemote) ShareTrustedKeys(ctx context.Context, peer model.Peer, keys []api.PublicKey) error {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return fmt.Errorf("%w: %w", pairing.ErrUnreachable, err)
	}
	defer c.Close()
	client, err := c.API()
	if err != nil {
		return fmt.Errorf("%w: %w", pairing.ErrUnreachable, err)
	}
	body := peerclient.ShareTrustedKeysRequest{Keys: make([]peerclient.TrustedPublicKey, len(keys))}
	for i, k := range keys {
		body.Keys[i] = peerclient.TrustedPublicKey{Alias: k.Alias, PublicKey: k.PublicKey}
	}
	resp, err := client.ShareTrustedKeysWithResponse(ctx, &peerclient.ShareTrustedKeysParams{}, body)
	if err != nil {
		return callError(err, false)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return &pairing.StatusError{Status: resp.StatusCode()}
	}
	return nil
}

var _ pairing.TrustedKeyRemote = PairRemote{}
