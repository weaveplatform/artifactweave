package authn

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ProvedByInternalPassword reports whether p signed in with the internal
// password its user has now. Principal.Password does not say that: it is
// also set for a login that a directory or an external provider proved,
// HTTP SSO's header included, whose PasswordRevision is that provider's
// proof and not the stored hash's digest. Such a user has no internal
// password as a rule, so an encrypted password, which stands for one, would
// authenticate nothing (#2733).
func ProvedByInternalPassword(ctx context.Context, users port.UserStore, p kernel.Principal) (bool, error) {
	if p.TokenID != "" {
		return false, nil
	}
	u, err := users.Get(ctx, model.FoldUsername(p.Name))
	if errors.Is(err, kernel.ErrNotFound) {
		// A transient external user, who stores nothing at all.
		return false, nil
	}
	if err != nil {
		return false, err //nolint:wrapcheck // a store error
	}
	return len(u.PasswordHash) != 0 && !u.InternalPasswordDisabled &&
		p.PasswordRevision == sha256.Sum256(u.PasswordHash), nil
}
