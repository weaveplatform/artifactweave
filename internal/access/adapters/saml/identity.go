package saml

import (
	"context"
	"fmt"

	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlsp"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
)

// identity is the verified assertion as ID-02 publishes it (research 44,
// XR-03 to XR-06):
//   - Username: the first value of name_id_attribute, else the NameID. A
//     transient NameID changes at every sign-in, so without a mapped value
//     it is refused here, as Assertion.SubjectKey refuses it.
//   - Subject: the mapped attribute's value, or the NameID's SubjectKey,
//     which qualifies it with its issuer.
//   - Email: the first value of email_attribute.
//   - Groups: every value of group_attribute while sync_groups is on; off,
//     the assertion reads no groups and memberships stay as they are.
//
// The groups ldap_group_settings finds are added after this, by the ACS
// (ldapGroups), since that lookup asks a directory.
func identity(st samlsettings.Setting, a *samlsp.Assertion, revision string) (accessapi.ExternalAssertion, error) {
	out := accessapi.ExternalAssertion{
		Provider: accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: st.Name},
		Revision: revision,
	}
	if st.NameIDAttribute != "" {
		if v := a.Attributes.Values(st.NameIDAttribute); len(v) > 0 && v[0] != "" {
			out.Username, out.Subject = v[0], "attribute:"+st.NameIDAttribute+":"+v[0]
		}
	}
	if out.Username == "" {
		if a.NameID.Format == string(crewsaml.TransientNameIDFormat) || a.Subject == "" {
			return accessapi.ExternalAssertion{}, errSubject
		}
		key, err := a.SubjectKey()
		if err != nil {
			return accessapi.ExternalAssertion{}, fmt.Errorf("%w: %w", errSubject, err)
		}
		out.Username, out.Subject = a.Subject, key
	}
	if st.EmailAttribute != "" {
		if v := a.Attributes.Values(st.EmailAttribute); len(v) > 0 {
			out.Email = v[0]
		}
	}
	if st.SyncGroups {
		out.GroupsRead = true
		if st.GroupAttribute != "" {
			out.Groups = append(out.Groups, a.Attributes.Values(st.GroupAttribute)...)
		}
	}
	return out, nil
}

// FederatedSource is the federated.Source of every SAML setting, read on
// every call in the transaction ctx carries (ruling R17): a setting created
// after start counts and publishes at the next call, and a deleted one
// stops counting. native and origin are native_login.enabled and
// native_login.origin: without both, no setting is enabled (owner decision
// 16).
func FederatedSource(settings Settings, native bool, origin string) federated.Source {
	on := nativeOn(native, origin)
	return func(ctx context.Context) ([]federated.Provider, error) {
		snap, err := settings.Current(ctx)
		if err != nil {
			return nil, fmt.Errorf("saml: settings: %w", err)
		}
		out := make([]federated.Provider, 0, len(snap.Settings))
		for _, st := range snap.Settings {
			out = append(out, federatedProvider{settings: settings, name: st.Name, native: on})
		}
		return out, nil
	}
}

// federatedProvider is one setting as publication reads it, by name: its
// settings are read again on every call, in ctx's transaction.
type federatedProvider struct {
	settings Settings
	name     string
	native   bool
}

func (p federatedProvider) Ref() accessapi.ExternalProvider {
	return accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: p.name}
}

// Settings maps the setting: auto_user_creation, allow_user_to_access_profile
// and sync_groups as they are, groups only added (owner decision 19), the
// SAML realm, and the email refreshed for an internal user too (XR-05). A
// setting deleted since it was listed reads as disabled.
func (p federatedProvider) Settings(ctx context.Context) (federated.Settings, error) {
	snap, err := p.settings.Current(ctx)
	if err != nil {
		return federated.Settings{}, fmt.Errorf("saml: settings: %w", err)
	}
	st, ok := snap.Setting(p.name)
	if !ok {
		return federated.Settings{}, nil
	}
	return federated.Settings{
		Enabled:          enabled(st, snap, p.native),
		Revision:         revisionOf(st, snap),
		AutoCreate:       st.AutoUserCreation,
		ProfileUpdatable: st.AllowUserToAccessProfile,
		// ldap_group_settings adds groups without sync_groups: in 7.x the
		// LDAP lookup is its own switch, and group_attribute's values are
		// read only under sync_groups (identity).
		SyncGroups:    st.SyncGroups || len(st.LDAPGroupSettings) > 0,
		InternalEmail: st.EmailAttribute != "",
	}, nil
}
