package api

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// DestinationActions are the actions a destination permission grants:
// distribute (EXECUTE) and delete (DELETE). Any other action in a stored
// destination section is kept by Access and ignored by Distribution.
const DestinationActions = ActionExecute | ActionDelete

// Destination is one entry of a Distribution permission's
// distribution_destinations: the edges whose site, city and country it
// matches. An empty field, or "*", matches every edge; SiteName also takes
// '*' wildcards, as a distribution rule does (decision 0023).
type Destination struct {
	SiteName     string
	CityName     string
	CountryCodes []string
}

// Matches reports whether an edge at site, city and country is one of d's.
// It is model.DistributionRule.Matches of the releases module with "*" as
// a whole field meaning any value: the site is a path.Match pattern, the
// city and the country codes compare in any case. Releases selects targets
// with that rule and checks them with this one, so the two must agree.
func (d Destination) Matches(site, city, country string) bool {
	if d.SiteName != "" {
		ok, err := path.Match(d.SiteName, site)
		if err != nil || !ok {
			return false
		}
	}
	if d.CityName != "" && d.CityName != "*" && !strings.EqualFold(d.CityName, city) {
		return false
	}
	if len(d.CountryCodes) > 0 && !slices.ContainsFunc(d.CountryCodes, func(c string) bool {
		return c == "*" || strings.EqualFold(c, country)
	}) {
		return false
	}
	return true
}

// NarrowedToken reports whether p authenticated with a token narrower than
// its user: one bound to a project, or whose scope neither acts as the user
// nor as an administrator. Such a token mints no token of its own, since
// scopes only narrow (decision 0005). It is here because only access may
// read a principal's token project.
func NarrowedToken(p kernel.Principal) bool {
	return p.TokenID != "" && (p.TokenProject != "" || !slices.ContainsFunc(p.Scope.Entries,
		func(e kernel.ScopeEntry) bool { return e.Kind == kernel.ScopeUser || e.Kind == kernel.ScopeAdmin }))
}

// DestinationPermission is the Distribution view of an Access v2 permission
// (decision 0023): its destination section's targets as destinations, and
// the destination actions that section grants to users and groups. The
// other sections of the same permission are not part of the view.
type DestinationPermission struct {
	Name         string
	Destinations []Destination
	// Users and Groups hold only DestinationActions bits.
	Users  map[string]Actions
	Groups map[string]Actions
}

// DestinationPermissions reads and writes Distribution permissions, which
// are the destination sections of the stored Access permissions, and
// answers whether a principal may distribute to or delete from an edge.
// Each call uses ctx for the store it reads, so a call inside a store
// transaction takes part in it. A missing permission or section is an
// error matching kernel.ErrNotFound, and a document Access refuses one
// matching kernel.ErrInvalid whose text after the sentinel is the reason.
type DestinationPermissions interface {
	// List returns every permission with a destination section, ordered by
	// name.
	List(ctx context.Context) ([]DestinationPermission, error)
	// Get returns the named permission's destination section.
	Get(ctx context.Context, name string) (DestinationPermission, error)
	// Put creates the permission with only a destination section, or
	// replaces the destination section of the stored one, keeping its
	// other sections and description, and returns what was stored.
	Put(ctx context.Context, p DestinationPermission) (DestinationPermission, error)
	// Delete removes the named permission's destination section, and the
	// permission itself when no other section is left.
	Delete(ctx context.Context, name string) error
	// Covers reports whether p may take action on the edge at site, city
	// and country: always for an administrator, otherwise when some
	// permission grants action to p's user or one of p's groups on a
	// destination that matches the edge. A token narrowed to resources or
	// a project covers no edge, and one narrowed to groups only through
	// those groups.
	Covers(ctx context.Context, p kernel.Principal, site, city, country string, action Actions) (bool, error)
}
