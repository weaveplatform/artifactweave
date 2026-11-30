package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	peerclient "github.com/weaveplatform/artifactweave/pkg/client/peer"
)

// KeyService is the receiving side of token key sharing that the peer
// API's PUT /token-keys calls (pairing.Service).
type KeyService interface {
	ReceiveTokenKeys(ctx context.Context, caller model.Peer, keys []accessapi.TokenKey) error
}

// ShareTokenKeys replaces the token keys imported from the calling peer
// (decision 0025, Constraints). The messages name no key: a refused key
// set is described, never echoed.
func (s PairServer) ShareTokenKeys(
	ctx context.Context,
	req peergen.ShareTokenKeysRequestObject,
) (peergen.ShareTokenKeysResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if req.Body == nil {
		return nil, apierror.New(http.StatusBadRequest, "The body is required")
	}
	if s.Keys == nil {
		return nil, fmt.Errorf("token key sharing unavailable: %w", errNoKeyService)
	}
	err := s.Keys.ReceiveTokenKeys(ctx, caller, keysFromServer(&req.Body.TokenKeys))
	switch {
	case errors.Is(err, pairing.ErrNotAccessPeer):
		return nil, apierror.New(http.StatusForbidden, "The caller does not hold access-federation with this instance")
	case errors.Is(err, pairing.ErrInvalidTokenKeys):
		return nil, apierror.New(http.StatusBadRequest,
			"token_keys must hold 1 to 64 RSA public keys with distinct kids")
	case err != nil:
		return nil, err //nolint:wrapcheck // the strict error handler answers 500 and logs the cause
	}
	return peergen.ShareTokenKeys204Response{}, nil
}

var errNoKeyService = errors.New("no token key service")

// ShareTokenKeys sends keys to peer's PUT /token-keys; the answer is
// verified with the key recorded for peer.
func (r PairRemote) ShareTokenKeys(ctx context.Context, peer model.Peer, keys []accessapi.TokenKey) error {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return fmt.Errorf("%w: %w", pairing.ErrUnreachable, err)
	}
	defer c.Close()
	api, err := c.API()
	if err != nil {
		return fmt.Errorf("%w: %w", pairing.ErrUnreachable, err)
	}
	resp, err := api.ShareTokenKeysWithResponse(ctx, &peerclient.ShareTokenKeysParams{},
		peerclient.ShareTokenKeysRequest{TokenKeys: keysToClient(keys)})
	if err != nil {
		return callError(err, false)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return &pairing.StatusError{Status: resp.StatusCode()}
	}
	return nil
}

var _ pairing.KeyRemote = PairRemote{}

func validUntil(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func validUntilPtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func keysFromServer(in *peergen.TokenKeys) []accessapi.TokenKey {
	if in == nil {
		return nil
	}
	out := make([]accessapi.TokenKey, 0, len(*in))
	for _, k := range *in {
		out = append(out, accessapi.TokenKey{Kid: k.Kid, PublicKey: k.PublicKey, ValidUntil: validUntil(k.ValidUntil)})
	}
	return out
}

func keysToServer(in []accessapi.TokenKey) *peergen.TokenKeys {
	if in == nil {
		return nil
	}
	out := make(peergen.TokenKeys, 0, len(in))
	for _, k := range in {
		out = append(out, peergen.TokenKey{Kid: k.Kid, PublicKey: k.PublicKey, ValidUntil: validUntilPtr(k.ValidUntil)})
	}
	return &out
}

func keysFromClient(in *peerclient.TokenKeys) []accessapi.TokenKey {
	if in == nil {
		return nil
	}
	out := make([]accessapi.TokenKey, 0, len(*in))
	for _, k := range *in {
		out = append(out, accessapi.TokenKey{Kid: k.Kid, PublicKey: k.PublicKey, ValidUntil: validUntil(k.ValidUntil)})
	}
	return out
}

func keysToClient(in []accessapi.TokenKey) peerclient.TokenKeys {
	out := make(peerclient.TokenKeys, 0, len(in))
	for _, k := range in {
		out = append(out, peerclient.TokenKey{Kid: k.Kid, PublicKey: k.PublicKey, ValidUntil: validUntilPtr(k.ValidUntil)})
	}
	return out
}

func keysToClientOptional(in []accessapi.TokenKey) *peerclient.TokenKeys {
	if in == nil {
		return nil
	}
	out := keysToClient(in)
	return &out
}
