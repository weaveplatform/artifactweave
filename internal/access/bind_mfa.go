package access

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
)

// mfaStatus binds accessapi.MFA over the MFA policy: each call runs its own
// transaction, which only Reset guards.
type mfaStatus struct{ m *federated.MFA }

func (b mfaStatus) Status(ctx context.Context, user string) (string, error) {
	out, err := b.m.StatusOf(ctx, user)
	return string(out), err //nolint:wrapcheck // the policy names its failure
}

func (b mfaStatus) Reset(ctx context.Context, user string) error { return b.m.Reset(ctx, user) } //nolint:wrapcheck // the policy names its failure
