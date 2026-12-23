package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

var _ accessapi.OAuthSettings = oauthSettings{}

// oauthSettings binds the OAuth SSO settings to the core service that the
// descriptor and GET /artifactory/api/oauth both go through. The callers hold
// the transaction and the administration guard, so the calls only join ctx's.
type oauthSettings struct {
	st Store
	// signIn is accessapi.Settings.SignInAvailable: whether an enabled
	// provider turns the internal password switch off.
	signIn bool
}

func (b oauthSettings) svc() oauth.Service {
	return oauth.Service{Configs: b.st.Configs(), InternalPasswords: b.st.Settings(), SignIn: b.signIn}
}

func (b oauthSettings) Settings(ctx context.Context) (accessapi.OAuthGeneral, []accessapi.OAuthProvider, error) {
	return b.svc().Settings(ctx) //nolint:wrapcheck // the service's errors are the contract's
}

func (b oauthSettings) Plan(ctx context.Context, ch accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	return b.svc().Plan(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}

func (b oauthSettings) Apply(ctx context.Context, ch accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	return b.svc().Apply(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}
