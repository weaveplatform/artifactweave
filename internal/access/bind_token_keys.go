package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
)

var _ accessapi.TokenKeys = tokenKeys{}

// tokenKeys binds the token service's key sharing (decision 0025). Errors
// pass through as the service gave them, for errors.Is.
type tokenKeys struct{ svc *token.Service }

func (b tokenKeys) Shared(ctx context.Context) ([]accessapi.TokenKey, error) {
	return b.svc.SharedKeys(ctx) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokenKeys) Import(ctx context.Context, peer string, keys []accessapi.TokenKey) error {
	return b.svc.ImportPeerKeys(ctx, peer, keys) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokenKeys) Imported(ctx context.Context, peer string) ([]accessapi.TokenKey, error) {
	return b.svc.PeerKeys(ctx, peer) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokenKeys) Drop(ctx context.Context, peer string) error {
	return b.svc.DropPeerKeys(ctx, peer) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokenKeys) OnRotate(fn func(context.Context)) { b.svc.OnRotate(fn) }
