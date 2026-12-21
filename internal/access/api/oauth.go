package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// OAuthGeneral is the switches of the OAuth SSO settings as other modules see
// them: the descriptor's security.oauthSettings block and GET
// /artifactory/api/oauth read and write the same values. They are stored and
// read by nothing until sign-in lands (OAUTH-02).
type OAuthGeneral struct {
	EnableIntegration        bool
	PersistUsers             bool
	AllowUserToAccessProfile bool
}

// OAuthProvider is one OAuth SSO provider as other modules see it: the
// effective settings, never the client secret. Type is one of github,
// openId, google or cloudfoundry, which is 7.x's spelling; it is not the
// workload OIDC provider vocabulary (ADR 0019). Domain is the Google
// Workspace domain and is set for google only.
type OAuthProvider struct {
	Name     string
	Enabled  bool
	Type     string
	ClientID string
	APIURL   string
	AuthURL  string
	TokenURL string
	Domain   string
}

// OAuthProviderChange is one provider a descriptor creates or updates. A nil
// field is left as stored, or takes its default on a provider the change
// creates. Secret is the one secret: nil keeps the stored value and an empty
// string is refused.
type OAuthProviderChange struct {
	Enabled  *bool
	Type     *string
	ClientID *string
	APIURL   *string
	AuthURL  *string
	TokenURL *string
	Domain   *string
	Secret   *string
}

// OAuthChange is the whole security.oauthSettings section a descriptor
// writes. A nil switch keeps its stored value. A non-nil Providers is the
// complete provider set: a provider it does not name is deleted, and a nil
// entry deletes the named one. A nil Providers leaves the providers alone.
type OAuthChange struct {
	EnableIntegration        *bool
	PersistUsers             *bool
	AllowUserToAccessProfile *bool
	Providers                *map[string]*OAuthProviderChange
}

// OAuthOutcome is what a change does, or with a plan would do, to a value.
type OAuthOutcome int

// The outcomes of an OAuthChange.
const (
	OAuthUnchanged OAuthOutcome = iota
	OAuthCreated
	OAuthUpdated
	OAuthDeleted
)

// OAuthResult is the outcome for the switches and for each provider the
// change names or deletes. Plan and Apply return the same shape.
type OAuthResult struct {
	General   OAuthOutcome
	Providers map[string]OAuthOutcome
}

// OAuthInvalid refuses a setting. Provider names the provider, "" for a
// switch or the section; Field is the descriptor's spelling of the field
// (authUrl, providerType), so the descriptor can name it in full. It matches
// kernel.ErrInvalid. Its text reaches clients and never carries a secret.
type OAuthInvalid struct {
	Provider string
	Field    string
	Reason   string
}

func (e *OAuthInvalid) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return e.Field + " " + e.Reason
}

// Unwrap makes a refusal match kernel.ErrInvalid.
func (e *OAuthInvalid) Unwrap() error { return kernel.ErrInvalid }

// OAuthSettings reads and writes the OAuth SSO settings for the
// configuration descriptor and the read route. Each call uses ctx for the
// store it reads or writes, so a call inside a store transaction takes part
// in it and a refused or failed descriptor writes nothing. A refusal is an
// *OAuthInvalid.
type OAuthSettings interface {
	// Settings returns the switches and every provider, by name.
	Settings(ctx context.Context) (OAuthGeneral, []OAuthProvider, error)
	// Plan checks the change against the stored settings and returns its
	// outcomes without writing.
	Plan(ctx context.Context, ch OAuthChange) (OAuthResult, error)
	// Apply checks the change as Plan does and writes what it changes.
	Apply(ctx context.Context, ch OAuthChange) (OAuthResult, error)
}
