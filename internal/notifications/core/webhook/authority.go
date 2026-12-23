package webhook

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrAuthorityUnavailable refuses webhook administration while an access
// contract is not wired. It is this package's own refusal so that core
// shapes no HTTP answer: the module root's binding is the one place that
// turns exactly this value into the not-implemented answer a client sees.
// Authority returns it unwrapped.
var ErrAuthorityUnavailable = errors.New("webhook administration: access contracts are not wired")

// ProjectGuard is the access module's guard that serializes a current
// authority snapshot with the changes that could revoke it.
type ProjectGuard interface {
	Guard(ctx context.Context) error
}

// CurrentCredential re-reads the credential a request authenticated with.
type CurrentCredential interface {
	Current(ctx context.Context, p kernel.Principal) (kernel.Principal, error)
}

// CurrentPermissions evaluates a principal's permissions as they stand now.
type CurrentPermissions interface {
	For(ctx context.Context, p kernel.Principal) (accessapi.Decider, error)
}

// Authority decides which webhook subscriptions a caller may manage, from
// the caller's current credential and permissions. Current is
// Administration.Authorize once the module root has bound the access
// contracts to it.
type Authority struct {
	Projects      ProjectGuard
	Authenticator CurrentCredential
	Authorizer    CurrentPermissions
	// ServiceURL is the configured platform URL that qualifies system
	// scopes; it never comes from a request.
	ServiceURL string
}

type deciderPolicy struct {
	decider    accessapi.Decider
	serviceURL string
	action     kernel.ScopeActions
}

func (p deciderPolicy) Any() bool { return p.decider.HasWebhookAccess(p.serviceURL, p.action) }
func (p deciderPolicy) Allows(projectKey, domain string) bool {
	return p.decider.ManagesWebhook(projectKey, domain, p.serviceURL, p.action)
}

// Current returns the caller's policy for action. An unauthenticated caller
// is refused before the missing-contracts check, so an anonymous request
// never learns whether the capability is wired.
func (a Authority) Current(ctx context.Context, action kernel.ScopeActions) (Policy, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, fmt.Errorf("webhook caller: %w", err)
	}
	if a.Projects == nil || a.Authenticator == nil || a.Authorizer == nil {
		return nil, ErrAuthorityUnavailable
	}
	// Administration enters the store transaction before calling this hook.
	// This guard precedes identity and subscription/secret locks and remains
	// held through the owner's mutation and commit.
	if err := a.Projects.Guard(ctx); err != nil {
		return nil, fmt.Errorf("guard webhook administration: %w", err)
	}
	p, err = a.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, kernel.ErrBadCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("current webhook credential: %w", err)
	}
	decider, err := a.Authorizer.For(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("current webhook permissions: %w", err)
	}
	if decider == nil {
		return nil, kernel.ErrForbidden
	}
	return deciderPolicy{decider: decider, serviceURL: a.ServiceURL, action: action}, nil
}
