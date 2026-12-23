package access

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// mfaStatus binds accessapi.MFA over the MFA policy: each call runs its own
// guarded transaction.
type mfaStatus struct {
	m  *federated.MFA
	st Store
}

func (b mfaStatus) Status(ctx context.Context, user string) (string, error) {
	var out model.MFAStatus
	err := b.st.Tx(ctx, func(ctx context.Context) error {
		u, err := b.st.Users().Get(ctx, model.FoldUsername(user))
		if err != nil {
			return fmt.Errorf("mfa status of %s: %w", user, err)
		}
		out, err = b.m.Status(ctx, u)
		return err //nolint:wrapcheck // the policy names its failure
	})
	return string(out), err //nolint:wrapcheck // wrapped above
}

func (b mfaStatus) Reset(ctx context.Context, user string) error { return b.m.Reset(ctx, user) } //nolint:wrapcheck // the policy names its failure
