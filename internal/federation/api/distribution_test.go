package api_test

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
)

// TestUnitValidCountryCode accepts assigned ISO 3166-1 alpha-2 codes in
// upper case only, and refuses reserved and user-assigned ones.
func TestUnitValidCountryCode(t *testing.T) {
	for _, ok := range []string{"AD", "GB", "US", "ZW", "SS", "BQ"} {
		if !api.ValidCountryCode(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "gb", "Gb", "UK", "EU", "XK", "AAA", "G", "ZZ"} {
		if api.ValidCountryCode(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestUnitDistributionSiteValid takes a report a receiver records: a site
// name, bounded names and an assigned country code or none.
func TestUnitDistributionSiteValid(t *testing.T) {
	long := strings.Repeat("x", api.MaxSiteField+1)
	for _, tc := range []struct {
		site api.DistributionSite
		want bool
	}{
		{api.DistributionSite{SiteName: "edge-eu"}, true},
		{api.DistributionSite{SiteName: "edge-eu", CityName: "Cardiff", CountryCode: "GB", EdgeRole: true}, true},
		{api.DistributionSite{SiteName: long[1:], CityName: long[1:]}, true},
		{api.DistributionSite{}, false},
		{api.DistributionSite{SiteName: long}, false},
		{api.DistributionSite{SiteName: "a", CityName: long}, false},
		{api.DistributionSite{SiteName: "a", CountryCode: "gb"}, false},
	} {
		if got := tc.site.Valid(); got != tc.want {
			t.Errorf("%+v: Valid %t, want %t", tc.site, got, tc.want)
		}
	}
}
