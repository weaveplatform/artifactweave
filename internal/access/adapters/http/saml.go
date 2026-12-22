package accesshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/access/core/saml"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The Access SAML settings (/access/api/v1/saml, SAML-01, research 05 "SAML
// settings"), which SAML sign-in (SAML-02) reads.

// samlTx runs fn for an administrator in one transaction under the
// administration guard, rechecking inside it that the caller is still an
// administrator: a token or a group change committed after the middleware's
// check must not reach the settings.
func (s AccessService) samlTx(ctx context.Context, fn func(context.Context, saml.Service) error) error {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the auth error carries its status
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	az, an := s.deps.API.Authorizer, s.deps.API.Authenticator
	if (az == nil) != (an == nil) {
		return fmt.Errorf("saml: incomplete authority bindings: %w", kernel.ErrStore)
	}
	svc := saml.Service{
		Configs: st.Configs(), Settings: st.Settings(),
		// Read in the SAML write's own transaction, as bind_saml.go does.
		LDAPGroups: func(ctx context.Context, name string) (bool, error) {
			groups, err := ldap.Service{Configs: st.Configs()}.GroupSettings(ctx)
			if err != nil {
				return false, err //nolint:wrapcheck // mapped by samlError
			}
			for _, g := range groups {
				if g.Name == name {
					return true, nil
				}
			}
			return false, nil
		},
	}
	// An enabled setting may write the internal password switch off
	// (saml.Service), which this instance's logins then apply at once.
	defer s.forgetPolicies()
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // fn's errors are mapped by samlError
		if err := st.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("saml: guard administration: %w", err)
		}
		if az != nil {
			p, _ := kernel.FromContext(ctx)
			current, err := an.Current(ctx, p)
			if err != nil {
				return fmt.Errorf("saml: current caller: %w", err)
			}
			decider, err := az.For(ctx, current)
			if err != nil {
				return fmt.Errorf("saml: current permissions: %w", err)
			}
			if decider == nil || !decider.IsAdmin() {
				return kernel.ErrForbidden
			}
		}
		return fn(ctx, svc)
	})
}

// samlError maps the service's errors: a refusal is 400 with its message, a
// name already taken 400, a missing name 404, authentication and
// authorization keep their statuses, and anything else is a 500 that names
// nothing internal.
func (s AccessService) samlError(ctx context.Context, op string, err error) error {
	var ae *apierror.Error
	var refused *accessapi.SAMLInvalid
	switch {
	case errors.As(err, &ae), errors.Is(err, kernel.ErrForbidden),
		errors.Is(err, kernel.ErrUnauthenticated), errors.Is(err, kernel.ErrAPIRestricted):
		return err
	case errors.As(err, &refused):
		return httpkit.BadRequestf("%s", refused.Error())
	case errors.Is(err, saml.ErrExists):
		return httpkit.BadRequestf("a SAML setting with that name already exists")
	case errors.Is(err, saml.ErrNotFound):
		return apierror.New(http.StatusNotFound, "no SAML setting has that name")
	default:
		return s.internalError(ctx, op, err)
	}
}

// samlWire is a setting as Access returns it: every field, so a client that
// compares what it sent with what it reads sees no difference, and the
// certificate byte for byte as stored. ldap_group_settings is left out when
// empty: platform_saml_settings does not mark it computed, so an empty array
// read back for an attribute it never set would show as a diff.
func samlWire(c accessapi.SAMLSetting) accessgen.SamlSetting {
	w := accessgen.SamlSetting{
		Name: &c.Name, EnableIntegration: &c.EnableIntegration, LoginUrl: &c.LoginURL, LogoutUrl: &c.LogoutURL,
		Certificate: &c.Certificate, ServiceProviderName: &c.ServiceProviderName,
		AutoUserCreation: &c.AutoUserCreation, AllowUserToAccessProfile: &c.AllowUserToAccessProfile,
		AutoRedirect: &c.AutoRedirect, SyncGroups: &c.SyncGroups, UseEncryptedAssertion: &c.UseEncryptedAssertion,
		VerifyAudienceRestriction: &c.VerifyAudienceRestriction, GroupAttribute: &c.GroupAttribute,
		EmailAttribute: &c.EmailAttribute, NameIdAttribute: &c.NameIDAttribute,
	}
	if len(c.LDAPGroupSettings) > 0 {
		w.LdapGroupSettings = &c.LDAPGroupSettings
	}
	return w
}

// samlChange reads a request body: every field the body leaves out is nil.
func samlChange(b accessgen.SamlSetting) accessapi.SAMLChange {
	ch := accessapi.SAMLChange{
		EnableIntegration: b.EnableIntegration, LoginURL: b.LoginUrl, LogoutURL: b.LogoutUrl,
		Certificate: b.Certificate, ServiceProviderName: b.ServiceProviderName,
		AutoUserCreation: b.AutoUserCreation, AllowUserToAccessProfile: b.AllowUserToAccessProfile,
		AutoRedirect: b.AutoRedirect, SyncGroups: b.SyncGroups, UseEncryptedAssertion: b.UseEncryptedAssertion,
		VerifyAudienceRestriction: b.VerifyAudienceRestriction, GroupAttribute: b.GroupAttribute,
		EmailAttribute: b.EmailAttribute, NameIDAttribute: b.NameIdAttribute, LDAPGroupSettings: b.LdapGroupSettings,
	}
	if b.Name != nil {
		ch.Name = *b.Name
	}
	return ch
}

// GetAllSamlSettings lists the settings by name (GET /access/api/v1/saml).
func (s AccessService) GetAllSamlSettings(
	ctx context.Context,
	_ accessgen.GetAllSamlSettingsRequestObject,
) (accessgen.GetAllSamlSettingsResponseObject, error) {
	var all []accessapi.SAMLSetting
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		var err error
		all, err = svc.List(ctx)
		return err //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "list SAML settings", err)
	}
	out := make(accessgen.GetAllSamlSettings200JSONResponse, 0, len(all))
	for _, c := range all {
		out = append(out, samlWire(c))
	}
	return out, nil
}

// CreateSamlSetting adds a setting and answers 201, the status the
// platform_saml_settings resource requires.
func (s AccessService) CreateSamlSetting(
	ctx context.Context,
	req accessgen.CreateSamlSettingRequestObject,
) (accessgen.CreateSamlSettingResponseObject, error) {
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a body with the SAML setting is required")
	}
	b := req.Body
	ch := samlChange(accessgen.SamlSetting{
		Name: &b.Name, EnableIntegration: b.EnableIntegration, LoginUrl: &b.LoginUrl, LogoutUrl: &b.LogoutUrl,
		Certificate: &b.Certificate, ServiceProviderName: &b.ServiceProviderName,
		AutoUserCreation: b.AutoUserCreation, AllowUserToAccessProfile: b.AllowUserToAccessProfile,
		AutoRedirect: b.AutoRedirect, SyncGroups: b.SyncGroups, UseEncryptedAssertion: b.UseEncryptedAssertion,
		VerifyAudienceRestriction: b.VerifyAudienceRestriction, GroupAttribute: b.GroupAttribute,
		EmailAttribute: b.EmailAttribute, NameIdAttribute: b.NameIdAttribute, LdapGroupSettings: b.LdapGroupSettings,
	})
	var c accessapi.SAMLSetting
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		var err error
		c, err = svc.Create(ctx, ch)
		return err //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "create SAML setting", err)
	}
	return accessgen.CreateSamlSetting201JSONResponse(samlWire(c)), nil
}

// GetSamlGeneralSettings returns the instance-wide switch.
func (s AccessService) GetSamlGeneralSettings(
	ctx context.Context,
	_ accessgen.GetSamlGeneralSettingsRequestObject,
) (accessgen.GetSamlGeneralSettingsResponseObject, error) {
	var g accessapi.SAMLGeneral
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		var err error
		g, err = svc.General(ctx)
		return err //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "get SAML general settings", err)
	}
	return accessgen.GetSamlGeneralSettings200JSONResponse{
		Enable: &g.Enable, CertificateIsPresent: &g.CertificatePresent,
	}, nil
}

// keepsSAMLGeneralBody keeps the bounded body of the general switch's PUT, so
// the handler can tell a missing enable from false.
func keepsSAMLGeneralBody(r *http.Request) bool {
	return r.Method == http.MethodPut && r.URL.Path == "/access/api/v1/saml/general_settings"
}

// UpdateSamlGeneralSettings stores the switch and answers 204.
func (s AccessService) UpdateSamlGeneralSettings(
	ctx context.Context,
	req accessgen.UpdateSamlGeneralSettingsRequestObject,
) (accessgen.UpdateSamlGeneralSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a body with enable is required")
	}
	// The generated body type reads a missing enable as false, which would
	// switch SAML off for a client that sent {}: the operation requires it.
	if raw := httpkit.RawBody(ctx); raw != nil {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields["enable"] == nil {
			return nil, httpkit.BadRequestf("enable is required")
		}
	}
	enable := req.Body.Enable
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		return svc.SetGeneral(ctx, enable) //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "set SAML general settings", err)
	}
	return accessgen.UpdateSamlGeneralSettings204Response{}, nil
}

// GetSamlSettingByName returns one setting.
func (s AccessService) GetSamlSettingByName(
	ctx context.Context,
	req accessgen.GetSamlSettingByNameRequestObject,
) (accessgen.GetSamlSettingByNameResponseObject, error) {
	var c accessapi.SAMLSetting
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		var err error
		c, err = svc.Get(ctx, req.Name)
		return err //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "get SAML setting", err)
	}
	return accessgen.GetSamlSettingByName200JSONResponse(samlWire(c)), nil
}

// UpdateSamlSetting replaces the setting the path names. A body name that
// differs from the path is refused; one left out takes the path's. Every
// other field the body leaves out keeps its stored value.
func (s AccessService) UpdateSamlSetting(
	ctx context.Context,
	req accessgen.UpdateSamlSettingRequestObject,
) (accessgen.UpdateSamlSettingResponseObject, error) {
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a body with the SAML setting is required")
	}
	ch := samlChange(*req.Body)
	switch {
	case ch.Name == "":
		ch.Name = req.Name
	case ch.Name != req.Name:
		return nil, httpkit.BadRequestf("name must match the name in the path")
	}
	var c accessapi.SAMLSetting
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		var err error
		c, err = svc.Replace(ctx, ch)
		return err //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "replace SAML setting", err)
	}
	return accessgen.UpdateSamlSetting200JSONResponse(samlWire(c)), nil
}

// DeleteSamlSetting removes a setting and answers 204.
func (s AccessService) DeleteSamlSetting(
	ctx context.Context,
	req accessgen.DeleteSamlSettingRequestObject,
) (accessgen.DeleteSamlSettingResponseObject, error) {
	if err := s.samlTx(ctx, func(ctx context.Context, svc saml.Service) error {
		return svc.Delete(ctx, req.Name) //nolint:wrapcheck // mapped by samlError
	}); err != nil {
		return nil, s.samlError(ctx, "delete SAML setting", err)
	}
	return accessgen.DeleteSamlSetting204Response{}, nil
}
