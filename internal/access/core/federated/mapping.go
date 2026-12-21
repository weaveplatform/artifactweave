package federated

import (
	"context"
	"errors"
	"fmt"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// PublishGroups implements authn.External: the group mapping of research
// 44, XR-06 (decisions 12 and 19). It runs in PublishExternal's
// transaction, after the provider's revision was checked there, and checks
// the revision the groups were asserted under again, which is part of the
// provider's.
//
// The wanted groups are the asserted names that exist as groups, matched
// exactly and case-sensitively (Ops never joins ops), and of GroupRealm
// when the provider sets one. Unknown names are ignored; no group is ever
// created. Then:
//
//   - the user joins each wanted group it is not in, and the provider is
//     recorded as having added that membership (Own);
//   - a membership the user already has is left as it is and stays the
//     administrator's, the auto-join groups' or another provider's;
//   - by default nothing is left: a sign-in only adds, as 7.x does for SAML
//     from 7.116.0, and removing memberships is SCIM's (P22);
//   - with ReplaceGroups, the user also leaves every group this provider
//     added that it no longer asserts, and with GroupRealm every group of
//     that realm it does not assert, LDAP-03's rule for HTTP SSO. A
//     membership the provider did not add, in any other realm, is never
//     touched.
func (l *Logins) PublishGroups(
	ctx context.Context,
	provider accessapi.ExternalProvider,
	name string,
	groups authn.ExternalGroups,
) error {
	p, ok, err := l.Registry.Provider(ctx, provider)
	if errors.Is(err, ErrDuplicateProvider) || (err == nil && !ok) {
		return nil
	}
	if err != nil {
		return err
	}
	s, err := p.Settings(ctx)
	if err != nil {
		return fmt.Errorf("federated: %s settings: %w", provider, err)
	}
	if !s.Enabled || !s.SyncGroups || groupsRevision(s.Revision, groups.Names) != groups.Revision {
		// Settings changed since the assertion: the next sign-in asserts the
		// groups again under the new ones.
		return nil
	}
	u, err := l.Store.Users().Get(ctx, model.FoldUsername(name))
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("federated: user %s: %w", name, err)
	}
	wanted, err := l.wanted(ctx, s, groups.Names)
	if err != nil {
		return err
	}
	owner := provider.String()
	owned, err := l.Store.ExternalMemberships().Owned(ctx, owner, u.Name)
	if err != nil {
		return fmt.Errorf("federated: %s memberships of %s: %w", provider, u.Name, err)
	}
	for _, g := range wanted {
		if slices.Contains(u.Groups, g) {
			continue
		}
		if err := l.Store.Groups().AddMembers(ctx, g, u.Name); err != nil {
			return fmt.Errorf("federated: %s joins %s: %w", u.Name, g, err)
		}
		if err := l.Store.ExternalMemberships().Own(ctx, owner, u.Name, g); err != nil {
			return fmt.Errorf("federated: %s owns %s in %s: %w", provider, u.Name, g, err)
		}
	}
	if !s.ReplaceGroups {
		return nil
	}
	for _, g := range u.Groups {
		if slices.Contains(wanted, g) {
			continue
		}
		leave := slices.Contains(owned, g)
		if !leave && s.GroupRealm != "" {
			if leave, err = l.inRealm(ctx, g, s.GroupRealm); err != nil {
				return err
			}
		}
		if !leave {
			continue
		}
		if err := l.Store.Groups().RemoveMembers(ctx, g, u.Name); err != nil {
			return fmt.Errorf("federated: %s leaves %s: %w", u.Name, g, err)
		}
		if err := l.Store.ExternalMemberships().Disown(ctx, owner, u.Name, g); err != nil {
			return fmt.Errorf("federated: %s disowns %s in %s: %w", provider, u.Name, g, err)
		}
	}
	return nil
}

// wanted is the asserted names that are existing groups, of s.GroupRealm
// when it is set, sorted and without repeats.
func (l *Logins) wanted(ctx context.Context, s Settings, names []string) ([]string, error) {
	var out []string
	for _, n := range names {
		g, err := l.Store.Groups().Get(ctx, n)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("federated: group %s: %w", n, err)
		}
		// The store's lookup is exact on SQLite, PostgreSQL and in memory;
		// compared again so no backend's collation could fold a name.
		if g.Name != n || (s.GroupRealm != "" && g.Realm != s.GroupRealm) {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (l *Logins) inRealm(ctx context.Context, group, realm string) (bool, error) {
	g, err := l.Store.Groups().Get(ctx, group)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("federated: group %s: %w", group, err)
	}
	return g.Realm == realm, nil
}
