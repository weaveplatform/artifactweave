package access

import (
	"context"
	"crypto"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/trusted"
)

var _ accessapi.TrustedKeys = trustedKeys{}

// trustedKeys binds the trusted key service over the key store. It builds
// the service on each call rather than in New, which must call no store
// method. Errors are the service's, unwrapped, so errors.Is with
// kernel.ErrInvalid, kernel.ErrConflict and kernel.ErrNotFound still applies.
type trustedKeys struct{ st port.Store }

func (b trustedKeys) svc() *trusted.Service { return trusted.New(b.st.Keys()) }

func (b trustedKeys) Add(ctx context.Context, alias, publicKey string) (accessapi.TrustedKey, error) {
	k, err := b.svc().Add(ctx, alias, publicKey)
	//nolint:wrapcheck // the service's errors are the contract's
	return trustedKey(k), err
}

func (b trustedKeys) Ensure(ctx context.Context, alias, publicKey string) (accessapi.TrustedKey, bool, error) {
	k, added, err := b.svc().Ensure(ctx, alias, publicKey)
	//nolint:wrapcheck // the service's errors are the contract's
	return trustedKey(k), added, err
}

func (b trustedKeys) List(ctx context.Context) ([]accessapi.TrustedKey, error) {
	keys, err := b.svc().List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the service's errors are the contract's
	}
	out := make([]accessapi.TrustedKey, len(keys))
	for i, k := range keys {
		out[i] = trustedKey(k)
	}
	return out, nil
}

func (b trustedKeys) Delete(ctx context.Context, kid string) error {
	//nolint:wrapcheck // the service's errors are the contract's
	return b.svc().Delete(ctx, kid)
}

func (b trustedKeys) Verify(ctx context.Context, message, signature []byte) (accessapi.TrustedKey, error) {
	k, err := b.svc().Verify(ctx, message, signature)
	//nolint:wrapcheck // the service's errors are the contract's
	return trustedKey(k), err
}

func (b trustedKeys) ByAlias(ctx context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	k, pub, err := b.svc().ByAlias(ctx, alias)
	//nolint:wrapcheck // the service's errors are the contract's
	return trustedKey(k), pub, err
}

func trustedKey(k model.TrustedKey) accessapi.TrustedKey {
	return accessapi.TrustedKey(k)
}
