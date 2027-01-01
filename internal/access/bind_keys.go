package access

import (
	"context"
	"errors"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.Keys = keys{}

// keys reads key pairs and certificates from the key store, which unseals
// them. Errors are the store's, unwrapped, so errors.Is(err,
// kernel.ErrNotFound) and each caller's own wrap still apply.
type keys struct{ st port.Store }

func (b keys) Keypair(ctx context.Context, name string) (accessapi.Keypair, error) {
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.Keys().Keypair(ctx, name)
}

func (b keys) Certificate(ctx context.Context, alias string) (accessapi.Certificate, error) {
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.Keys().Certificate(ctx, alias)
}

var _ accessapi.KeypairEnsurer = keys{}

// EnsureKeypair stores k, and when the name is taken returns the pair that
// holds it: two first creations of one name agree on the winner's pair.
func (b keys) EnsureKeypair(ctx context.Context, k accessapi.Keypair) (accessapi.Keypair, error) {
	err := b.st.Keys().CreateKeypair(ctx, k)
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		//nolint:wrapcheck // the store's errors are the contract's
		return accessapi.Keypair{}, err
	}
	//nolint:wrapcheck // the store's errors are the contract's
	return b.st.Keys().Keypair(ctx, k.Name)
}
