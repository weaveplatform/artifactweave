package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SAMLSetting is one SAML identity-provider setting as other modules see
// it. The descriptor's security.samlSettings block and the Access SAML API
// read and write the same settings, so one value describes both. The
// certificate is the identity provider's public X.509 certificate, so
// nothing here is secret.
type SAMLSetting struct {
	Name                      string
	EnableIntegration         bool
	LoginURL                  string
	LogoutURL                 string
	Certificate               string
	ServiceProviderName       string
	AutoUserCreation          bool
	AllowUserToAccessProfile  bool
	AutoRedirect              bool
	SyncGroups                bool
	UseEncryptedAssertion     bool
	VerifyAudienceRestriction bool
	GroupAttribute            string
	EmailAttribute            string
	NameIDAttribute           string
	// LDAPGroupSettings names the LDAP group settings whose groups are
	// resolved for users who sign in through this setting.
	LDAPGroupSettings []string
}

// SAMLChange is one setting a descriptor or request creates or updates. A
// nil field is left as stored, or takes its default on a setting the change
// creates; a set string, even an empty one, replaces the stored value.
type SAMLChange struct {
	Name string

	EnableIntegration         *bool
	LoginURL                  *string
	LogoutURL                 *string
	Certificate               *string
	ServiceProviderName       *string
	AutoUserCreation          *bool
	AllowUserToAccessProfile  *bool
	AutoRedirect              *bool
	SyncGroups                *bool
	UseEncryptedAssertion     *bool
	VerifyAudienceRestriction *bool
	GroupAttribute            *string
	EmailAttribute            *string
	NameIDAttribute           *string
	LDAPGroupSettings         *[]string
}

// SAMLOutcome is what a change does, or with a plan would do, to its
// setting.
type SAMLOutcome int

// The outcomes of a SAMLChange.
const (
	SAMLUnchanged SAMLOutcome = iota
	SAMLCreated
	SAMLUpdated
)

// SAMLResult names a change's setting and its outcome.
type SAMLResult struct {
	Name    string
	Outcome SAMLOutcome
}

// SAMLGeneral is the instance-wide SAML switch. CertificatePresent reports
// the service provider certificate; no code installs one yet, so it is false
// until SAML-02.
type SAMLGeneral struct {
	Enable             bool
	CertificatePresent bool
}

// SAMLInvalid refuses a setting. Field is the Access API's name of the field
// it is about ("login_url"), or "" for the setting as a whole, so each
// surface can name the field in its own spelling. It matches
// kernel.ErrInvalid. Its text reaches clients.
type SAMLInvalid struct {
	// Name is the setting refused, which a descriptor names; the Access API
	// addresses one setting per request, so its message leaves it out.
	Name   string
	Field  string
	Reason string
}

func (e *SAMLInvalid) Error() string {
	if e.Field == "" {
		return "the SAML setting " + e.Reason
	}
	return e.Field + " " + e.Reason
}

// Unwrap makes a refusal match kernel.ErrInvalid.
func (e *SAMLInvalid) Unwrap() error { return kernel.ErrInvalid }

// SAMLSettings reads and writes the SAML settings for the configuration
// descriptor. Each call uses ctx for the store it reads or writes, so a call
// inside a store transaction takes part in it and a refused or failed
// descriptor writes nothing. A refusal is a *SAMLInvalid. SAML-02's adapter
// signs users in through the enabled settings.
type SAMLSettings interface {
	// Settings returns every setting, by name.
	Settings(ctx context.Context) ([]SAMLSetting, error)
	// Plan checks every change against the stored settings and returns each
	// one's outcome, in the order given, without writing. groups, when not
	// nil, is the set of LDAP group setting names a setting may name, for a
	// descriptor whose own changes create or delete group settings that are
	// not yet stored; nil means the stored ones.
	Plan(ctx context.Context, changes []SAMLChange, groups []string) ([]SAMLResult, error)
	// Apply checks the changes as Plan does, against the stored LDAP group
	// settings, and writes those that change a setting.
	Apply(ctx context.Context, changes []SAMLChange) ([]SAMLResult, error)
}
