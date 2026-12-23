package accesstest

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// StaticOAuthSettings is an OAuth settings source (oauth.Source) holding one
// enabled openId provider under an enabled integration, for tests outside
// access that mount the sign-in callbacks without storing settings: the
// router's status and HEAD inventories. Its endpoints are never reached
// unless a state it issued comes back.
func StaticOAuthSettings(p accessapi.OAuthProvider, secret string) oauth.Source {
	return staticOAuth{p: p, secret: secret}
}

type staticOAuth struct {
	p      accessapi.OAuthProvider
	secret string
}

func (s staticOAuth) Snapshot(context.Context) (oauth.Snapshot, error) {
	return oauth.Snapshot{
		Revision: "static",
		General:  oauth.General{OAuthGeneral: accessapi.OAuthGeneral{EnableIntegration: true}, Revision: "static"},
		Providers: []oauth.Provider{{
			OAuthProvider: s.p, Secret: oauth.SecretOf(s.secret), Revision: "static",
		}},
	}, nil
}
