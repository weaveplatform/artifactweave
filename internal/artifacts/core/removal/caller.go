package removal

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// CurrentCaller is the Authorize over the access module's contracts: under
// the projects guard, the credential a removal was requested with as it
// resolves now, and its current permissions. A credential that no longer
// resolves is kernel.ErrBadCredentials, and missing contracts are
// kernel.ErrStore, so a module built without them removes nothing.
func CurrentCaller(access accessapi.API) Authorize {
	return func(ctx context.Context, reference kernel.CredentialReference) (kernel.Principal, accessapi.Decider, error) {
		if access.Projects == nil || access.Authenticator == nil || access.Authorizer == nil {
			return kernel.Principal{}, nil, fmt.Errorf("removal access contracts unavailable: %w", kernel.ErrStore)
		}
		if err := access.Projects.Guard(ctx); err != nil {
			return kernel.Principal{}, nil, fmt.Errorf("guard removal authority: %w", err)
		}
		p, err := access.Authenticator.Current(ctx, reference.Principal())
		if errors.Is(err, kernel.ErrNotFound) {
			return kernel.Principal{}, nil, kernel.ErrBadCredentials
		}
		if err != nil {
			return kernel.Principal{}, nil, fmt.Errorf("current removal credential: %w", err)
		}
		d, err := access.Authorizer.For(ctx, p)
		if err != nil {
			return kernel.Principal{}, nil, fmt.Errorf("current removal permissions: %w", err)
		}
		return p, d, nil
	}
}
