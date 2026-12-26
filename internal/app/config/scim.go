package config

import (
	"fmt"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// SCIMSignInLDAP is the scim.sign_in_provider value that names the LDAP
// directories, which are no external provider and so have no kind:name.
const SCIMSignInLDAP = "ldap"

// SCIM holds the one SCIM option 7.x does not define (P22 owner decisions 47
// and 52). SCIM itself has no switch: its routes are authorised by scope.
type SCIM struct {
	// SignInProvider names the one identity provider that may sign in a
	// user SCIM created who has never signed in: "ldap", or kind:name as
	// accessapi.ExternalProvider.String spells a provider. Empty lets no
	// provider sign such a user in. It is not checked against the stored
	// providers, which are created and deleted at run time: a value that
	// names no enabled provider links nobody.
	SignInProvider string `yaml:"sign_in_provider"`
}

func setSCIM(s *SCIM, sub, key, value string) error {
	if sub == "sign_in_provider" {
		s.SignInProvider = value
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnknownKey, key)
}

func (s SCIM) validate() []error {
	if s.SignInProvider == "" || s.SignInProvider == SCIMSignInLDAP {
		return nil
	}
	// The first colon ends the kind: a provider name may hold one itself.
	kind, name, ok := strings.Cut(s.SignInProvider, ":")
	if ok && name != "" && slices.Contains(accessapi.ExternalKinds(), kind) {
		return nil
	}
	return []error{fmt.Errorf("%w: scim.sign_in_provider %q must be empty, %q or <kind>:<name> with a kind of %s",
		ErrInvalidValue, s.SignInProvider, SCIMSignInLDAP, strings.Join(accessapi.ExternalKinds(), ", "))}
}
