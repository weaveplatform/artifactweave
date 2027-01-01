package access

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

var _ accessapi.Authorizer = authorizer{}

// authorizer evaluates permissions over the store's permissions and groups.
// Every Decider it returns goes through authz.AsAPI, so a nil evaluator is a
// nil interface, never a typed nil.
type authorizer struct {
	st            Store
	repositories  artifactsapi.ProjectRepositoryReader
	authenticator *authn.Authenticator
}

// sources is what an evaluation reads, read through the caller's context.
func (b authorizer) sources(anonymousEnabled bool) authz.Sources {
	src := authz.Sources{
		Permissions: b.st.Permissions(), Groups: b.st.Groups(), Users: b.st.Users(), AnonymousEnabled: anonymousEnabled,
	}
	if b.repositories != nil {
		src.Projects, src.Roles, src.Repositories = b.st.Projects(), project.Service{Store: b.st}, b.repositories
	}
	return src
}

// identities binds the refresh of a verified principal (authz.Identities)
// over the store. TransientGroups is set only with an authenticator: the
// method value of a nil *authn.Authenticator is not nil, and would be called.
func (b authorizer) identities() authz.Identities {
	i := authz.Identities{Store: b.st}
	if b.authenticator != nil {
		i.TransientGroups = b.authenticator.TransientGroups
	}
	return i
}

func (b authorizer) Authorize(
	ctx context.Context,
	p kernel.Principal,
	anonymousEnabled bool,
) (kernel.Principal, accessapi.Decider, error) {
	var d *authz.Decider
	err := b.identities().Snapshot(ctx, func(ctx context.Context) error {
		var err error
		p, err = b.identities().Identity(ctx, p)
		if err != nil {
			return fmt.Errorf("auth: permissions: %w", err)
		}
		p, d, err = authn.Authorize(ctx, b.sources(anonymousEnabled), p)
		return err //nolint:wrapcheck // authn supplies the public auth: permissions envelope
	})
	if err != nil {
		return kernel.Principal{}, nil, err //nolint:wrapcheck // preserve the existing authorization error envelope
	}
	return p, authz.AsAPI(d), nil
}

// For is the evaluation that a handler without the request's decider made
// itself (the item kit's AccessFor), with its error texts.
func (b authorizer) For(ctx context.Context, p kernel.Principal) (accessapi.Decider, error) {
	var d *authz.Decider
	err := b.identities().Snapshot(ctx, func(ctx context.Context) error {
		var on bool
		err := b.st.Settings().Get(ctx, settings.SettingAnonymousAccess, &on)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("anonymous access setting: %w", err)
		}
		p, err = b.identities().Identity(ctx, p)
		if err != nil {
			return fmt.Errorf("evaluate permissions: %w", err)
		}
		d, err = authz.New(ctx, b.sources(on), accessapi.SubjectOf(p))
		if err != nil {
			return fmt.Errorf("evaluate permissions: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the snapshot preserves the binding's existing envelopes
	}
	return authz.AsAPI(d), nil
}

func (b authorizer) ManagesResources(ctx context.Context, d accessapi.Decider) (bool, error) {
	dec, ok := authz.FromAPI(d)
	if !ok {
		return false, nil
	}
	//nolint:wrapcheck // the evaluator names the read that failed
	return dec.ManagesResources(ctx, b.st.Users(), b.st.Groups())
}

func (b authorizer) Decide(
	ctx context.Context,
	s accessapi.Subject,
	anonymousEnabled bool,
) (accessapi.Decider, error) {
	var d *authz.Decider
	err := b.identities().Snapshot(ctx, func(ctx context.Context) error {
		var err error
		d, err = authz.New(ctx, b.sources(anonymousEnabled), s)
		return err //nolint:wrapcheck // Decide publishes the evaluator's error for its caller to wrap
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // callers wrap, each with its own text
	}
	return authz.AsAPI(d), nil
}
