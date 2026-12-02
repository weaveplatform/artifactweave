package permission

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The include-pattern prefixes that hold a Distribution destination in a
// destination section's target (decision 0023). Access documents the
// section but not how a target names an edge, so the encoding is
// artifactweave's: one target per destination, its site, city and each
// country code one pattern apiece. A pattern without one of these prefixes,
// as the platform provider may send, constrains nothing.
const (
	sitePrefix    = "site/"
	cityPrefix    = "city/"
	countryPrefix = "country/"
)

// EncodeDestinations returns the targets of a destination section holding
// ds. A target's key is its patterns joined by ";", or "*" for a
// destination that names nothing; equal destinations collapse into one,
// and two whose keys collide only because a name holds ";" get "#2" and so
// on, so none is lost.
func EncodeDestinations(ds []accessapi.Destination) map[string]model.Target {
	out := make(map[string]model.Target, len(ds))
	for _, d := range ds {
		include := []string{}
		if d.SiteName != "" {
			include = append(include, sitePrefix+d.SiteName)
		}
		if d.CityName != "" {
			include = append(include, cityPrefix+d.CityName)
		}
		for _, c := range d.CountryCodes {
			include = append(include, countryPrefix+c)
		}
		key := strings.Join(include, ";")
		if key == "" {
			key = "*"
		}
		for n := 2; ; n++ {
			had, taken := out[key]
			if !taken {
				out[key] = model.Target{Include: include, Exclude: []string{}}
				break
			}
			if slices.Equal(had.Include, include) {
				break
			}
			key = strings.Join(include, ";") + "#" + strconv.Itoa(n)
		}
	}
	return out
}

// DecodeDestinations reads the destinations of a destination section's
// targets, in key order. Of several site or city patterns in one target
// the first counts.
func DecodeDestinations(targets map[string]model.Target) []accessapi.Destination {
	out := make([]accessapi.Destination, 0, len(targets))
	for _, key := range slices.Sorted(maps.Keys(targets)) {
		var d accessapi.Destination
		for _, p := range targets[key].Include {
			switch {
			case strings.HasPrefix(p, sitePrefix) && d.SiteName == "":
				d.SiteName = strings.TrimPrefix(p, sitePrefix)
			case strings.HasPrefix(p, cityPrefix) && d.CityName == "":
				d.CityName = strings.TrimPrefix(p, cityPrefix)
			case strings.HasPrefix(p, countryPrefix):
				d.CountryCodes = append(d.CountryCodes, strings.TrimPrefix(p, countryPrefix))
			}
		}
		out = append(out, d)
	}
	return out
}

// DestinationOf is p's destination section as Distribution sees it, and
// whether p has one. Only the destination actions of each grant show; a
// principal that holds none of them is left out.
func DestinationOf(p model.Permission) (accessapi.DestinationPermission, bool) {
	r, ok := p.Resources[accessapi.ResourceDestination]
	if !ok {
		return accessapi.DestinationPermission{}, false
	}
	return accessapi.DestinationPermission{
		Name:         p.Name,
		Destinations: DecodeDestinations(r.Targets),
		Users:        destinationGrants(r.Actions.Users),
		Groups:       destinationGrants(r.Actions.Groups),
	}, true
}

func destinationGrants(in map[string]accessapi.Actions) map[string]accessapi.Actions {
	out := map[string]accessapi.Actions{}
	for name, a := range in {
		if a&accessapi.DestinationActions != 0 {
			out[name] = a & accessapi.DestinationActions
		}
	}
	return out
}

// PutDestination creates the named permission with only a destination
// section, or replaces the destination section of the stored one and keeps
// its description and other sections, and reports whether it created it.
// Only the new section is validated: the others were when they were
// stored, and the repositories they name belong to the artifacts module,
// which the Distribution API does not reach.
func (s Service) PutDestination(ctx context.Context, d accessapi.DestinationPermission) (bool, error) {
	for _, dest := range d.Destinations {
		if _, err := path.Match(dest.SiteName, ""); err != nil {
			return false, invalidf("Site name '%s' is not a valid pattern", dest.SiteName)
		}
	}
	section := model.Resource{
		Actions: model.Grants{Users: d.Users, Groups: d.Groups},
		Targets: EncodeDestinations(d.Destinations),
	}
	return s.writeChecked(ctx, d.Name,
		func(old model.Permission, _ bool) (model.Permission, error) {
			p := model.Permission{Name: d.Name, Description: old.Description}
			p.Resources = maps.Clone(old.Resources)
			if p.Resources == nil {
				p.Resources = map[accessapi.ResourceType]model.Resource{}
			}
			p.Resources[accessapi.ResourceDestination] = section
			return p, nil
		},
		func(ctx context.Context, p model.Permission) error {
			only := p
			only.Resources = map[accessapi.ResourceType]model.Resource{
				accessapi.ResourceDestination: section,
			}
			return s.Validate(ctx, only)
		},
	)
}

// DropResource removes one section of the named permission, and the
// permission itself when no section is left: Distribution's delete removes
// what it shows, and an Access permission emptied by it would be a name
// that grants nothing. ErrNotFound when the permission or the section is
// missing.
func (s Service) DropResource(ctx context.Context, name string, rt accessapi.ResourceType) error {
	return s.tx(ctx, func(ctx context.Context) error {
		old, err := s.Store.Permissions().Get(ctx, name)
		if errors.Is(err, kernel.ErrNotFound) {
			return notFound(name)
		}
		if err != nil {
			return fmt.Errorf("permission: get %s: %w", name, err)
		}
		if _, ok := old.Resources[rt]; !ok {
			return fmt.Errorf("%w: Permission '%s' has no %s resource", ErrNotFound, name, rt)
		}
		if len(old.Resources) == 1 {
			return s.Store.Permissions().Delete(ctx, name)
		}
		p := old
		p.Resources = maps.Clone(old.Resources)
		delete(p.Resources, rt)
		p.Updated = s.now()
		return s.Store.Permissions().Update(ctx, p)
	})
}

// CoversDestination reports whether some permission grants every action in
// want, in its destination section, to user or to one of groups on a
// destination matching the edge at site, city and country. An empty user
// counts only the groups, as a token narrowed to groups acts. The actions
// and the destination must come from the same permission.
func (s Service) CoversDestination(
	ctx context.Context,
	user string,
	groups []string,
	site, city, country string,
	want accessapi.Actions,
) (bool, error) {
	ps, err := s.Store.Permissions().ForPrincipal(ctx, model.FoldUsername(user), groups)
	if err != nil {
		return false, fmt.Errorf("permission: by principal: %w", err)
	}
	for _, p := range ps {
		r, ok := p.Resources[accessapi.ResourceDestination]
		if !ok {
			continue
		}
		var held accessapi.Actions
		if user != "" {
			held |= r.Actions.Users[model.FoldUsername(user)]
		}
		for _, g := range groups {
			held |= r.Actions.Groups[g]
		}
		if !held.Has(want) {
			continue
		}
		if slices.ContainsFunc(DecodeDestinations(r.Targets), func(d accessapi.Destination) bool {
			return d.Matches(site, city, country)
		}) {
			return true, nil
		}
	}
	return false, nil
}
