package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// HTTPSSOConfig is the HTTP single sign-on settings as other modules see
// them. The descriptor's security.httpSsoSettings and the Access API at
// /access/api/v1/httpsso read and write the same singleton, so one value
// describes both. Proxied turns HTTP SSO login on (HSSO-02), and is refused
// while no proxy is trusted; the reverse proxies trusted to assert a user are
// an application setting (http_sso.trusted_proxies), never part of this
// value.
type HTTPSSOConfig struct {
	Proxied                   bool
	AutoCreateUser            bool
	AllowUserToAccessProfile  bool
	RemoteUserRequestVariable string
	SyncLDAPGroups            bool
}

// HTTPSSOChange is the fields a request or descriptor sets; a nil field is
// left as stored, or takes its default where nothing is stored or a PUT
// replaces the document.
type HTTPSSOChange struct {
	Proxied                   *bool
	AutoCreateUser            *bool
	AllowUserToAccessProfile  *bool
	RemoteUserRequestVariable *string
	SyncLDAPGroups            *bool
}

// HTTPSSOOutcome is what a change does, or with a plan would do, to the
// stored settings.
type HTTPSSOOutcome int

// The outcomes of an HTTPSSOChange.
const (
	HTTPSSOUnchanged HTTPSSOOutcome = iota
	HTTPSSOCreated
	HTTPSSOUpdated
)

// HTTPSSOInvalid refuses the settings. Field is the Access API's name of the
// field it is about; its text starts with it. It matches kernel.ErrInvalid.
type HTTPSSOInvalid struct {
	Field  string
	Reason string
}

func (e *HTTPSSOInvalid) Error() string { return e.Field + ": " + e.Reason }

// Unwrap makes a refusal match kernel.ErrInvalid.
func (e *HTTPSSOInvalid) Unwrap() error { return kernel.ErrInvalid }

// HTTPSSOSettings reads and writes the HTTP SSO settings for the
// configuration descriptor. Each call uses ctx for the store it reads or
// writes, so a call inside a store transaction takes part in it. A refusal
// is an *HTTPSSOInvalid.
type HTTPSSOSettings interface {
	// Settings returns the stored settings, or the defaults when none were
	// written.
	Settings(ctx context.Context) (HTTPSSOConfig, error)
	// Plan checks a change against the stored settings without writing.
	Plan(ctx context.Context, change HTTPSSOChange) (HTTPSSOOutcome, error)
	// Apply checks the change as Plan does and writes it when it changes
	// the settings.
	Apply(ctx context.Context, change HTTPSSOChange) (HTTPSSOOutcome, error)
	// Forget makes a change that has committed apply to the very next
	// request: HTTP SSO login reads the settings again. The descriptor
	// calls it after its transaction commits.
	Forget()
}
