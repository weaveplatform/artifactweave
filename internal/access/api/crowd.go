package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// CrowdConfig is the Atlassian Crowd integration as other modules see it: the
// effective settings, never the application password. The descriptor's
// security.crowdSettings section and the Access API's /access/api/v1/crowd
// read and write the same document, so one value describes both.
type CrowdConfig struct {
	EnableIntegration          bool
	ServerURL                  string
	ApplicationName            string
	SessionValidationInterval  int64
	UseDefaultProxy            bool
	AutoUserCreation           bool
	AllowUserToAccessProfile   bool
	CustomCookieTokenKey       string
	DirectAuthentication       bool
	OverrideAllGroupsUponLogin bool
}

// CrowdChange is a change to the Crowd settings. A nil field is left as
// stored, or takes its default when a write replaces the settings. Password
// is the one secret: nil keeps the stored password, and a set value replaces
// it. The empty string is refused (CrowdInvalid), because a client that omits
// the field already keeps it.
type CrowdChange struct {
	EnableIntegration          *bool
	ServerURL                  *string
	ApplicationName            *string
	Password                   *string
	SessionValidationInterval  *int64
	UseDefaultProxy            *bool
	AutoUserCreation           *bool
	AllowUserToAccessProfile   *bool
	CustomCookieTokenKey       *string
	DirectAuthentication       *bool
	OverrideAllGroupsUponLogin *bool
}

// CrowdOutcome is what a change does, or with a plan would do, to the stored
// settings.
type CrowdOutcome int

// The outcomes of a CrowdChange.
const (
	CrowdUnchanged CrowdOutcome = iota
	CrowdCreated
	CrowdUpdated
)

// CrowdInvalid refuses the Crowd settings. Field is the Access API's name of
// the field it is about ("server_url"), or "" for the settings as a whole, so
// each surface can name the field in its own spelling. It matches
// kernel.ErrInvalid. Its text reaches clients and never carries the password.
type CrowdInvalid struct {
	Field  string
	Reason string
}

func (e *CrowdInvalid) Error() string {
	if e.Field == "" {
		return "the Crowd settings " + e.Reason
	}
	return e.Field + " " + e.Reason
}

// Unwrap makes a refusal match kernel.ErrInvalid.
func (e *CrowdInvalid) Unwrap() error { return kernel.ErrInvalid }

// CrowdSettings reads and writes the Crowd settings for the configuration
// descriptor. Each call uses ctx for the store it reads or writes, so a call
// inside a store transaction takes part in it and a refused or failed
// descriptor writes nothing. A refusal is a *CrowdInvalid.
type CrowdSettings interface {
	// Settings returns the stored settings, or the defaults before any write.
	Settings(ctx context.Context) (CrowdConfig, error)
	// Plan checks the change against the stored settings and returns what
	// Apply would do, without writing.
	Plan(ctx context.Context, change CrowdChange) (CrowdOutcome, error)
	// Apply checks the change as Plan does and writes it when it changes
	// anything, so applying the same change again keeps the revision.
	Apply(ctx context.Context, change CrowdChange) (CrowdOutcome, error)
}
