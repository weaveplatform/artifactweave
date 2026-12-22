package saml

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
)

// LDAPGroups is the LDAP side of ldap_group_settings: one snapshot of the
// LDAP settings, read in its own guarded transaction, and the search of one
// user's groups through a group setting, which asks the directory outside
// any transaction (ldap.Sync.Search).
type LDAPGroups struct {
	Snapshot func(ctx context.Context) (ldap.Snapshot, error)
	Search   func(ctx context.Context, g accessapi.LDAPGroupSetting, username string) ([]ldap.FoundGroup, error)
}

// ldapGroups adds to a the groups each of st's ldap_group_settings finds for
// a.Username. A missing group setting, an unreadable snapshot or a
// directory that cannot answer skips that setting with a warning: the
// sign-in goes on with the groups found elsewhere (issue #2632, step 7).
// It runs before complete and with no transaction open, so a slow
// directory holds no lock.
func (s *Service) ldapGroups(ctx context.Context, st samlsettings.Setting, a *accessapi.ExternalAssertion) {
	if len(st.LDAPGroupSettings) == 0 {
		return
	}
	// The lookup counts as reading groups even when it finds none, as
	// sync_groups does: sign-ins only add (owner decision 19), so a read
	// that found nothing removes nothing.
	a.GroupsRead = true
	if s.d.LDAP.Snapshot == nil || s.d.LDAP.Search == nil {
		s.log().WarnContext(ctx, "saml: no LDAP directory; ldap_group_settings skipped", "setting", st.Name)
		return
	}
	snap, err := s.d.LDAP.Snapshot(ctx)
	if err != nil {
		s.log().WarnContext(ctx, "saml: LDAP settings unreadable; ldap_group_settings skipped",
			"setting", st.Name, "error", err.Error())
		return
	}
	for _, name := range st.LDAPGroupSettings {
		gs, ok := snap.GroupSetting(name)
		if !ok {
			s.log().WarnContext(ctx, "saml: LDAP group setting missing; skipped", "setting", st.Name, "ldap_group_setting", name)
			continue
		}
		found, err := s.d.LDAP.Search(ctx, gs.LDAPGroupSetting, a.Username)
		if err != nil {
			s.log().WarnContext(ctx, "saml: LDAP group search failed; skipped",
				"setting", st.Name, "ldap_group_setting", name, "error", err.Error())
			continue
		}
		for _, f := range found {
			// An imported LDAP group is stored under its lower-case name
			// (ldap.LocalName); the directory's own spelling would match no
			// local group and add nothing.
			a.Groups = append(a.Groups, ldap.LocalName(f.Name))
		}
	}
}
