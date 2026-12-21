package oauth

import (
	"net/url"
	"slices"
	"strings"
	"unicode"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// The provider types 7.x's OAuth SSO page lists, spelled as its YAML
// providerType takes them. They are not workload OIDC's vocabulary
// (access/core/oidc), which ADR 0019 keeps apart.
const (
	TypeGitHub       = "github"
	TypeOpenID       = "openId"
	TypeGoogle       = "google"
	TypeCloudFoundry = "cloudfoundry"
)

// Types lists the provider types in the order the page lists them.
func Types() []string { return []string{TypeGitHub, TypeOpenID, TypeGoogle, TypeCloudFoundry} }

// The field names a refusal carries: the descriptor's spelling, so the
// descriptor prefixes them with the section and the provider and nothing
// else needs to rename them.
const (
	FieldName     = "name"
	FieldType     = "providerType"
	FieldClientID = "id"
	FieldSecret   = "secret"
	FieldAPIURL   = "apiUrl"
	FieldAuthURL  = "authUrl"
	FieldTokenURL = "tokenUrl"
	FieldDomain   = "domain"
)

func refuse(provider, field, reason string) error {
	return &accessapi.OAuthInvalid{Provider: provider, Field: field, Reason: reason}
}

// validate checks a provider as it will be stored. hasSecret says whether a
// client secret will be stored with it. The rules are local engineering
// choices (research 05, "OAuth SSO settings"): JFrog documents the fields
// and which are required, not their validation, and each rule refuses a
// value that sign-in could never use rather than storing it to fail there.
func validate(p accessapi.OAuthProvider, hasSecret bool) error {
	name := p.Name
	switch {
	case name == "":
		return refuse(name, FieldName, "is required")
	case strings.Contains(name, "/"):
		// The map key is the document key and the snapshot hash's unit.
		return refuse(name, FieldName, "must not contain /")
	case strings.ContainsFunc(name, unicode.IsControl):
		// The snapshot revision separates names with NUL.
		return refuse(name, FieldName, "must not contain control characters")
	}
	if !slices.Contains(Types(), p.Type) {
		return refuse(name, FieldType, "must be one of "+strings.Join(Types(), ", "))
	}
	if p.ClientID == "" {
		return refuse(name, FieldClientID, "is required")
	}
	if !hasSecret {
		return refuse(name, FieldSecret, "is required")
	}
	for _, u := range []struct{ field, value string }{
		{FieldAuthURL, p.AuthURL}, {FieldTokenURL, p.TokenURL}, {FieldAPIURL, p.APIURL},
	} {
		if err := validURL(name, u.field, u.value); err != nil {
			return err
		}
	}
	switch {
	case p.Type == TypeGoogle && p.Domain == "":
		return refuse(name, FieldDomain, "is required for a google provider: the Google Workspace domain accepted for authentication")
	case p.Type != TypeGoogle && p.Domain != "":
		return refuse(name, FieldDomain, "is only for a google provider")
	}
	return nil
}

// validURL requires an absolute URL with a host and no credentials. It is
// https, except that http is accepted for a loopback host, ADR 0019's
// local-development exception, which lets sign-in's models run on loopback
// test servers.
func validURL(provider, field, raw string) error {
	if raw == "" {
		return refuse(provider, field, "is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return refuse(provider, field, "must be an absolute https URL with a host")
	}
	if u.User != nil {
		// The URL is returned and exported; a credential in it would escape
		// the sealed secret.
		return refuse(provider, field, "must not carry credentials")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && accessapi.LoopbackHost(u.Hostname()):
	default:
		return refuse(provider, field, "must be an https URL; http is accepted only for localhost and loopback addresses")
	}
	return nil
}
