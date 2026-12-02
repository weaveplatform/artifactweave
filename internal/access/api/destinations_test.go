package api_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitNarrowedToken: a password and a user- or admin-scoped token are
// not narrowed; a groups or resource scope, or a project, is.
func TestUnitNarrowedToken(t *testing.T) {
	groups := kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeGroups, Names: []string{"g"}}}}
	admin := kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeAdmin}}}
	for _, c := range []struct {
		name string
		p    kernel.Principal
		want bool
	}{
		{"password", kernel.Principal{Name: "ann", Scope: groups}, false},
		{"user token", kernel.Principal{Name: "ann", TokenID: "t", Scope: kernel.UserScope()}, false},
		{"admin token", kernel.Principal{Name: "ann", TokenID: "t", Scope: admin}, false},
		{"groups token", kernel.Principal{Name: "ann", TokenID: "t", Scope: groups}, true},
		{"project token", kernel.Principal{Name: "ann", TokenID: "t", TokenProject: "p", Scope: kernel.UserScope()}, true},
	} {
		if got := api.NarrowedToken(c.p); got != c.want {
			t.Errorf("%s: NarrowedToken = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestUnitDestinationMatches: a destination matches as a distribution rule
// does (site wildcards, city and country in any case, empty matching all),
// with "*" as a whole city or country matching any, and a malformed site
// pattern matching nothing.
func TestUnitDestinationMatches(t *testing.T) {
	for _, c := range []struct {
		name                string
		d                   api.Destination
		site, city, country string
		want                bool
	}{
		{"empty matches every edge", api.Destination{}, "us-east", "", "", true},
		{"site wildcard", api.Destination{SiteName: "eu-*"}, "eu-west", "", "", true},
		{"site wildcard elsewhere", api.Destination{SiteName: "eu-*"}, "us-east", "", "", false},
		{"star site", api.Destination{SiteName: "*"}, "us-east", "", "", true},
		{"bad site pattern", api.Destination{SiteName: "["}, "[", "", "", false},
		{"city any case", api.Destination{CityName: "paris"}, "s", "Paris", "FR", true},
		{"other city", api.Destination{CityName: "Paris"}, "s", "Lyon", "FR", false},
		{"star city", api.Destination{CityName: "*"}, "s", "Lyon", "FR", true},
		{"country listed", api.Destination{CountryCodes: []string{"de", "FR"}}, "s", "", "fr", true},
		{"country not listed", api.Destination{CountryCodes: []string{"DE"}}, "s", "", "FR", false},
		{"star country", api.Destination{CountryCodes: []string{"*"}}, "s", "", "FR", true},
		{
			"every field must match",
			api.Destination{SiteName: "eu-*", CityName: "Paris", CountryCodes: []string{"FR"}},
			"eu-west", "Paris", "DE", false,
		},
	} {
		if got := c.d.Matches(c.site, c.city, c.country); got != c.want {
			t.Errorf("%s: Matches = %v, want %v", c.name, got, c.want)
		}
	}
}
