package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.Tokens = tokens{}

// tokens binds the token service. The access/api requests carry the
// service's fields in its order and types, so each converts to the
// service's request directly and issuance keeps every rule of decision 0005.
// Errors pass through as the service gave them, for errors.Is.
type tokens struct {
	svc *token.Service
	st  Store
}

func (b tokens) Issue(
	ctx context.Context,
	r accessapi.TokenRequest,
) (accessapi.IssuedToken, error) {
	issued, err := b.svc.Issue(ctx, token.Request(r))
	if err != nil {
		return accessapi.IssuedToken{}, err //nolint:wrapcheck // the service's errors are the contract's
	}
	return issuedOf(issued), nil
}

func (b tokens) IssueRegistry(
	ctx context.Context,
	r accessapi.RegistryTokenRequest,
) (accessapi.IssuedToken, error) {
	issued, err := b.svc.IssueRegistry(ctx, token.RegistryRequest(r))
	if err != nil {
		return accessapi.IssuedToken{}, err //nolint:wrapcheck // the service's errors are the contract's
	}
	return issuedOf(issued), nil
}

func (b tokens) RevokeValue(ctx context.Context, raw string) error {
	return b.svc.RevokeValue(ctx, raw) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokens) EncryptedPassword(ctx context.Context, p kernel.Principal) (string, error) {
	proved, err := authn.ProvedByInternalPassword(ctx, b.st.Users(), p)
	if err != nil {
		return "", fmt.Errorf("encrypted password user: %w", err)
	}
	if !proved {
		return "", accessapi.ErrNoInternalPassword
	}
	//nolint:wrapcheck // the service's errors are the contract's
	return b.svc.EncryptedPassword(ctx, p.Name)
}

// DeleteExpired reads the store directly, as the garbage collector does: the
// service keeps no state about expired records.
func (b tokens) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	//nolint:wrapcheck // the store's errors are the contract's; the collector wraps them
	return b.st.Tokens().DeleteExpired(ctx, before)
}

// Refresh is the service's RefreshAs, with its refusals translated to the
// contract's: the service's own sentinels live in access core, which no
// other module may import.
func (b tokens) Refresh(
	ctx context.Context,
	r accessapi.RefreshRequest,
) (accessapi.IssuedToken, error) {
	issued, err := b.svc.RefreshAs(ctx, r.RefreshToken, token.RefreshCheck{
		Username: r.Username, TokenID: r.TokenID,
	})
	switch {
	case err == nil:
		return issuedOf(issued), nil
	case errors.Is(err, kernel.ErrAPIRestricted):
		return accessapi.IssuedToken{}, kernel.ErrAPIRestricted
	case errors.Is(err, token.ErrRefreshOtherUser):
		return accessapi.IssuedToken{}, accessapi.ErrRefreshOtherUser
	case errors.Is(err, authn.ErrInvalidToken):
		return accessapi.IssuedToken{}, accessapi.ErrInvalidRefresh
	}
	return accessapi.IssuedToken{}, err //nolint:wrapcheck // the service's errors are the contract's
}

// tokenPage is how many token records List reads per store call; a
// variable so that a test can cross a page cheaply.
var tokenPage = 500

// List reads every stored token a page at a time and keeps those with the
// description: the store filters by subject and purpose only, and a marker
// in the description, unlike a purpose, survives a refresh and lets a user
// hold many.
func (b tokens) List(ctx context.Context, description string) ([]accessapi.TokenInfo, error) {
	now := time.Now()
	var out []accessapi.TokenInfo
	page := kernel.Page{Limit: tokenPage}
	for {
		recs, next, err := b.st.Tokens().List(ctx, port.TokenFilter{}, page)
		if err != nil {
			return nil, fmt.Errorf("list tokens: %w", err)
		}
		for _, r := range recs {
			if r.Description == description && !r.Expired(now) {
				out = append(out, infoOf(b.svc, r))
			}
		}
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

func infoOf(svc *token.Service, r model.Token) accessapi.TokenInfo {
	return accessapi.TokenInfo{
		ID: r.ID, Subject: r.Subject, Issuer: svc.Issuer(), IssuedAt: r.IssuedAt,
		ExpiresAt: r.ExpiresAt, Refreshable: r.Refreshable,
	}
}

func (b tokens) RevokeID(ctx context.Context, id string) error {
	return b.svc.Revoke(ctx, id) //nolint:wrapcheck // the service's errors are the contract's
}

func (b tokens) RevokeRefresh(ctx context.Context, raw string) error {
	return b.svc.RevokeRefresh(ctx, raw) //nolint:wrapcheck // the service's errors are the contract's
}

// issuedOf is what callers read of an issued token: its secrets and lifetime,
// and from its record its id and issue time.
func issuedOf(i token.Issued) accessapi.IssuedToken {
	return accessapi.IssuedToken{
		AccessToken:    i.AccessToken,
		RefreshToken:   i.RefreshToken,
		ReferenceToken: i.ReferenceToken,
		ExpiresIn:      i.ExpiresIn,
		TokenID:        i.Record.ID,
		IssuedAt:       i.Record.IssuedAt,
		Scope:          i.Record.Scope,
	}
}
