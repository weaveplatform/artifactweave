package descriptor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// samlSection is security.samlSettings, the one block of SAML settings 7.x's
// YAML carries. It reads and writes the Access setting named samlDefaultName,
// the name JFrog's SAML page gives the original setting [I]; no 7.x source
// shows how the single block migrated to named settings. Applying an enabled
// setting turns sign-in through it on (SAML-02).
const (
	samlSection     = "samlSettings"
	samlDefaultName = "Default"
)

// samlStrings and samlFlags map the descriptor's camelCase fields of the
// samlSettings block, as JFrog's "Security Configurations in Artifactory
// YAML" spells them, to the change's fields. The mapping is explicit so a
// field one surface adds cannot reach the other unnoticed. noAutoUserCreation,
// the inverse of Access's auto_user_creation, is handled in samlFields.
// nameIdAttribute is applied, though JFrog documents that setting it through
// the PATCH "has no effect: the request returns 200": that is a defect, and
// an unapplied field would succeed silently (research 06).
var (
	samlStrings = map[string]func(*accessapi.SAMLChange) **string{
		"loginUrl":            func(c *accessapi.SAMLChange) **string { return &c.LoginURL },
		"logoutUrl":           func(c *accessapi.SAMLChange) **string { return &c.LogoutURL },
		"certificate":         func(c *accessapi.SAMLChange) **string { return &c.Certificate },
		"serviceProviderName": func(c *accessapi.SAMLChange) **string { return &c.ServiceProviderName },
		"groupAttribute":      func(c *accessapi.SAMLChange) **string { return &c.GroupAttribute },
		"emailAttribute":      func(c *accessapi.SAMLChange) **string { return &c.EmailAttribute },
		"nameIdAttribute":     func(c *accessapi.SAMLChange) **string { return &c.NameIDAttribute },
	}
	samlFlags = map[string]func(*accessapi.SAMLChange) **bool{
		"enableIntegration":         func(c *accessapi.SAMLChange) **bool { return &c.EnableIntegration },
		"allowUserToAccessProfile":  func(c *accessapi.SAMLChange) **bool { return &c.AllowUserToAccessProfile },
		"useEncryptedAssertion":     func(c *accessapi.SAMLChange) **bool { return &c.UseEncryptedAssertion },
		"autoRedirect":              func(c *accessapi.SAMLChange) **bool { return &c.AutoRedirect },
		"syncGroups":                func(c *accessapi.SAMLChange) **bool { return &c.SyncGroups },
		"verifyAudienceRestriction": func(c *accessapi.SAMLChange) **bool { return &c.VerifyAudienceRestriction },
	}
)

// samlNames rewrites the Access API's field names in a refusal into the
// descriptor's.
var samlNames = strings.NewReplacer(
	"service_provider_name", "serviceProviderName",
	"verify_audience_restriction", "verifyAudienceRestriction",
	"name_id_attribute", "nameIdAttribute",
	"email_attribute", "emailAttribute",
	"group_attribute", "groupAttribute",
	"login_url", "loginUrl",
	"logout_url", "logoutUrl",
)

// parseSAML reads security.samlSettings. The block is a single mapping that
// names the Default setting; a null block is refused, as every named
// section's is, because deleting the setting goes through
// DELETE /access/api/v1/saml/Default.
func parseSAML(security map[string]any, p *Patch) error {
	v, present := security[samlSection]
	if !present {
		return nil
	}
	if v == nil {
		return nullRefused("security." + samlSection)
	}
	block, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: security.samlSettings must be a mapping", ErrInvalid)
	}
	ch := accessapi.SAMLChange{Name: samlDefaultName}
	for _, name := range slices.Sorted(maps.Keys(block)) {
		where := "security.samlSettings." + name
		var err error
		switch {
		case name == "noAutoUserCreation":
			var inverse *bool
			if err = setFlag(where, block[name], &inverse); err == nil {
				create := !*inverse
				ch.AutoUserCreation = &create
			}
		case samlStrings[name] != nil:
			err = setString(where, block[name], samlStrings[name](&ch))
		case samlFlags[name] != nil:
			err = setFlag(where, block[name], samlFlags[name](&ch))
		default:
			// ldapGroupSettings is Access-only: the YAML page documents no
			// such field, so it is refused with the rest.
			err = fmt.Errorf("%w: security.samlSettings: unknown field %s", ErrInvalid, name)
		}
		if err != nil {
			return err
		}
	}
	p.SAML = append(p.SAML, ch)
	return nil
}

// planSAML checks the patch's SAML settings against the stored ones and
// records their outcomes, before anything is written. A setting may name an
// LDAP group setting the same patch creates, which is not stored yet, so
// when the patch changes group settings the names that exist once it is
// applied are passed along.
func planSAML(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if len(p.SAML) == 0 {
		return nil
	}
	if d.SAML == nil {
		return fmt.Errorf("security.samlSettings: no SAML binding: %w", kernel.ErrStore)
	}
	groups, err := groupsAfter(ctx, d, p)
	if err != nil {
		return err
	}
	results, err := d.SAML.Plan(ctx, p.SAML, groups)
	if err != nil {
		return samlError(err)
	}
	for _, r := range results {
		name := "security." + samlSection
		switch r.Outcome {
		case accessapi.SAMLCreated:
			res.Created = append(res.Created, name)
		case accessapi.SAMLUpdated:
			res.Updated = append(res.Updated, name)
		case accessapi.SAMLUnchanged:
			res.Unchanged = append(res.Unchanged, name)
		}
	}
	return nil
}

// groupsAfter returns the LDAP group setting names that exist once the
// patch's own group changes are applied, or nil when it makes none, which
// leaves the stored names in force.
func groupsAfter(ctx context.Context, d Deps, p *Patch) ([]string, error) {
	if len(p.LDAPGroups) == 0 && !p.LDAPGroupsCleared {
		return nil, nil
	}
	if d.LDAPGroups == nil {
		return nil, fmt.Errorf("security.ldapGroupSettings: no LDAP group binding: %w", kernel.ErrStore)
	}
	stored, err := d.LDAPGroups.GroupSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read LDAP group settings: %w", err)
	}
	changes, err := ldapGroupChanges(ctx, d, p)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(stored)+len(changes))
	for _, g := range stored {
		names[g.Name] = true
	}
	for _, ch := range changes {
		names[ch.Name] = !ch.Delete
	}
	out := []string{}
	for name, exists := range names {
		if exists {
			out = append(out, name)
		}
	}
	return out, nil
}

// applySAML writes the patch's SAML settings inside the patch's transaction,
// after the LDAP group settings they may name.
func applySAML(ctx context.Context, d Deps, p *Patch) error {
	if len(p.SAML) == 0 {
		return nil
	}
	if d.SAML == nil {
		return fmt.Errorf("security.samlSettings: no SAML binding: %w", kernel.ErrStore)
	}
	if _, err := d.SAML.Apply(ctx, p.SAML); err != nil {
		return fmt.Errorf("security.samlSettings: %w", samlError(err))
	}
	return nil
}

// samlError turns access's refusal into the descriptor's: ErrInvalid, the
// block named, and the fields in the descriptor's spelling.
func samlError(err error) error {
	var refused *accessapi.SAMLInvalid
	if errors.As(err, &refused) {
		return fmt.Errorf("%w: security.samlSettings: %s", ErrInvalid, samlNames.Replace(refused.Error()))
	}
	return err
}
