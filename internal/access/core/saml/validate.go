package saml

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/url"
	"strings"
	"unicode"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// The Access API's names for the fields a refusal can name. The descriptor
// maps them to its own spelling, so both surfaces name the same rule.
const (
	FieldName                      = "name"
	FieldLoginURL                  = "login_url"
	FieldLogoutURL                 = "logout_url"
	FieldCertificate               = "certificate"
	FieldServiceProviderName       = "service_provider_name"
	FieldEmailAttribute            = "email_attribute"
	FieldGroupAttribute            = "group_attribute"
	FieldNameIDAttribute           = "name_id_attribute"
	FieldVerifyAudienceRestriction = "verify_audience_restriction"
	FieldLDAPGroupSettings         = "ldap_group_settings"
)

// baseURLPrefix is the placeholder platform_saml_settings documents for a
// logout_url relative to this server's base URL.
const baseURLPrefix = "{baseUrl}"

type invalid = accessapi.SAMLInvalid

func refuse(field, reason string) error { return &invalid{Field: field, Reason: reason} }

// validate checks a setting as it will be stored. The rules are artifactweave
// choices (research 05, "SAML settings"), except that the five create fields
// are required and verify_audience_restriction cannot be disabled, which JFrog
// documents. Each refuses a value SAML-02's sign-in could never use, rather
// than storing it to fail at login. groups, when not nil, replaces the stored
// LDAP group setting names ldap_group_settings may name.
func (s Service) validate(ctx context.Context, c accessapi.SAMLSetting, groups []string) error {
	switch {
	case c.Name == "":
		return refuse(FieldName, "is required")
	case strings.Contains(c.Name, "/"):
		// GET and DELETE address a setting by one path segment.
		return refuse(FieldName, "must not contain /")
	case strings.ContainsFunc(c.Name, unicode.IsControl):
		// The snapshot revision separates names with NUL.
		return refuse(FieldName, "must not contain control characters")
	}
	if c.LoginURL == "" {
		return refuse(FieldLoginURL, "is required")
	}
	if !httpURL(c.LoginURL) {
		return refuse(FieldLoginURL, "must be an http:// or https:// URL with a host and no credentials")
	}
	if c.LogoutURL == "" {
		return refuse(FieldLogoutURL, "is required")
	}
	if !strings.HasPrefix(c.LogoutURL, baseURLPrefix) && !httpURL(c.LogoutURL) {
		return refuse(FieldLogoutURL, "must be an http:// or https:// URL with a host and no credentials, or begin with {baseUrl}")
	}
	if c.ServiceProviderName == "" {
		return refuse(FieldServiceProviderName, "is required")
	}
	if c.Certificate == "" {
		return refuse(FieldCertificate, "is required")
	}
	if !oneCertificate(c.Certificate) {
		return refuse(FieldCertificate, "must be one X.509 certificate, as a PEM CERTIFICATE block or base64 DER")
	}
	for _, a := range []struct{ field, value string }{
		{FieldEmailAttribute, c.EmailAttribute},
		{FieldGroupAttribute, c.GroupAttribute},
		{FieldNameIDAttribute, c.NameIDAttribute},
	} {
		// platform_saml_settings sends "" for an attribute it leaves unset,
		// so empty means not set; only a blank value is refused.
		if a.value != "" && strings.TrimSpace(a.value) == "" {
			return refuse(a.field, "must not be blank")
		}
	}
	if !c.VerifyAudienceRestriction {
		return refuse(FieldVerifyAudienceRestriction, "cannot be disabled")
	}
	return s.checkGroups(ctx, c.LDAPGroupSettings, groups)
}

func (s Service) checkGroups(ctx context.Context, names, known []string) error {
	for _, name := range names {
		found := false
		switch {
		case known != nil:
			for _, k := range known {
				found = found || k == name
			}
		case s.LDAPGroups != nil:
			var err error
			if found, err = s.LDAPGroups(ctx, name); err != nil {
				return err
			}
		}
		if !found {
			return refuse(FieldLDAPGroupSettings, "names no LDAP group setting: "+name)
		}
	}
	return nil
}

// httpURL reports whether raw is an absolute http or https URL with a host
// and no userinfo, which the redirect to the identity provider could follow.
func httpURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// oneCertificate reports whether raw is exactly one X.509 certificate, as a
// PEM CERTIFICATE block (surrounding whitespace allowed) or as bare base64
// DER, the two forms identity providers' metadata and consoles give. An
// expired certificate passes: SAML-02 decides signature trust.
func oneCertificate(raw string) bool {
	if strings.Contains(raw, "-----BEGIN") {
		block, rest := pem.Decode([]byte(raw))
		if block == nil || block.Type != "CERTIFICATE" || strings.TrimSpace(string(rest)) != "" {
			return false
		}
		_, err := x509.ParseCertificate(block.Bytes)
		return err == nil
	}
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, raw)
	der, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return false
	}
	_, err = x509.ParseCertificate(der)
	return err == nil
}
